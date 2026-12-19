"use client";

// Converting between mobile money and MEC for the donor's wallet. Top up: pay with mobile money and the charity's reserve sends the MEC to the
// wallet. Cash out: the wallet sends MEC to the reserve and the mobile money comes back to the phone, approved with the account's passkey. Both are
// at a fixed rate the charity sets (shown before anything is asked), within limits. In provider mode a hosted ramp provider does the top-up instead.
import { useCallback, useEffect, useState } from "react";
import { donor, explain, type RampConfig, type RampOrder, type RampQuote } from "@/lib/donor";
import { formatTs } from "@/lib/format";
import { BlockIcon, CheckIcon } from "@/components/icons";

const DONE = new Set(["completed", "refunded", "failed", "expired", "needs_review"]);

// {asset} is MEC, or the stablecoin the treasury holds.
const STATUS: Record<string, string> = {
  awaiting_payment: "Waiting for you to approve on your phone",
  collected: "Payment received, sending your {asset}",
  sending: "Sending your {asset} to the charity",
  received: "{asset} received, paying your mobile money",
  paying: "Paying your mobile money",
  refunding: "Returning your {asset}",
  completed: "Done",
  refunded: "Refunded: your {asset} was returned",
  failed: "Did not go through, nothing was taken",
  expired: "Expired, nothing was taken",
  needs_review: "The charity is looking at this order",
};

function OrderView({ order, onChange, onSimulate, busy, asset }: { order: RampOrder; onChange: () => void; onSimulate: () => void; busy: boolean; asset: string }) {
  const ok = order.status === "completed";
  return (
    <div className="stack-8" aria-live="polite">
      <p className={ok ? "status status-ok" : "status"}>
        {ok && <CheckIcon />}
        {order.kind === "topup" ? "Top-up" : "Cash-out"} of ${order.usd} ({order.local_amount} {order.currency}): {(STATUS[order.status] ?? order.status).replaceAll("{asset}", asset)}
      </p>
      {order.sandbox && <p className="caption">Test network: no real mobile money moves.</p>}
      {order.can_simulate && (
        <button className="btn btn-primary btn-block" type="button" onClick={onSimulate} disabled={busy} aria-busy={busy}>
          {busy ? "Approving" : "Approve on my phone (test)"}
        </button>
      )}
      {order.events.length > 0 && (
        <ul className="rows" aria-label="Order history">
          {order.events.map((e, i) => (
            <li key={i} className="row">
              <div className="row-main">
                <p className="small">{e.detail}</p>
                <p className="caption">{formatTs(e.at)}</p>
              </div>
            </li>
          ))}
        </ul>
      )}
      {DONE.has(order.status) && (
        <button className="btn btn-secondary btn-compact" type="button" onClick={onChange}>
          Make another
        </button>
      )}
    </div>
  );
}

export function DonorRamp({ onChanged }: { onChanged: () => void }) {
  const [cfg, setCfg] = useState<RampConfig | null>(null);
  const [tab, setTab] = useState<"topup" | "cashout">("topup");
  const [usd, setUsd] = useState("10");
  const [currency, setCurrency] = useState("");
  const [phone, setPhone] = useState("");
  const [quote, setQuote] = useState<RampQuote | null>(null);
  const [quoteError, setQuoteError] = useState("");
  const [order, setOrder] = useState<RampOrder | null>(null);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [link, setLink] = useState("");

  useEffect(() => {
    donor.rampConfig().then(
      (c) => {
        setCfg(c);
        if (c.currencies?.length) setCurrency(c.currencies[0].code);
      },
      () => setCfg({ enabled: false }),
    );
  }, []);

  const asset = cfg?.asset ?? "MEC";
  const amount = Number(usd);
  const valid = Number.isFinite(amount) && amount >= (cfg?.min_usd ?? 1) && Math.abs(amount * 100 - Math.round(amount * 100)) < 1e-6;

  // A quote follows what the donor types, so the price is on screen before anything is asked of them.
  useEffect(() => {
    setQuote(null);
    setQuoteError("");
    if (!cfg?.enabled || cfg.mode !== "float" || !valid || !currency) return;
    const t = setTimeout(() => {
      donor.rampQuote(tab, amount, currency).then(setQuote, (e) => setQuoteError(explain(e)));
    }, 400);
    return () => clearTimeout(t);
  }, [cfg, tab, usd, currency, valid, amount]);

  // Follow an order until it ends.
  const orderId = order?.id;
  const open = order && !DONE.has(order.status);
  const refresh = useCallback(async () => {
    if (!orderId) return;
    try {
      const o = await donor.rampOrder(orderId);
      setOrder(o);
      if (DONE.has(o.status)) onChanged();
    } catch {
      /* the next look tries again */
    }
  }, [orderId, onChanged]);
  useEffect(() => {
    if (!open) return;
    const t = setInterval(refresh, 4000);
    return () => clearInterval(t);
  }, [open, refresh]);

  async function start() {
    setError("");
    setBusy("Starting");
    try {
      if (tab === "topup") {
        const r = await donor.rampTopUp(amount, currency, phone);
        if ("checkout_url" in r) setLink(r.checkout_url);
        else setOrder(r);
      } else {
        setBusy("Approve on your device");
        setOrder(await donor.rampCashOut(amount, currency, phone));
        onChanged();
      }
    } catch (e) {
      setError(explain(e));
    }
    setBusy("");
  }

  async function simulate() {
    if (!order) return;
    setBusy("Approving");
    try {
      setOrder(await donor.rampSimulate(order.id));
      onChanged();
    } catch (e) {
      setError(explain(e));
    }
    setBusy("");
  }

  if (!cfg?.enabled) return null;

  if (cfg.mode === "provider") {
    return (
      <section className="panel stack-12" aria-labelledby="ramp-title">
        <h2 id="ramp-title" className="section-heading">Add funds with mobile money</h2>
        <p className="small">A ramp partner takes your mobile money and sends {asset} straight to your wallet address. Your balance above shows it when it arrives.</p>
        {link ? (
          <a className="btn btn-primary btn-block" href={link} target="_blank" rel="noopener noreferrer">Continue to our ramp partner</a>
        ) : (
          <button className="btn btn-primary btn-block" type="button" disabled={!!busy} onClick={start}>Get a link</button>
        )}
        {cfg.sell_url && <a className="small" href={cfg.sell_url} target="_blank" rel="noopener noreferrer">Cash out {asset} to mobile money with the partner</a>}
        {error && <p className="status status-error" role="alert"><BlockIcon size={14} />{error}</p>}
      </section>
    );
  }

  const stale = cfg.currencies?.find((c) => c.code === currency)?.stale;
  return (
    <section className="panel stack-12" aria-labelledby="ramp-title">
      <h2 id="ramp-title" className="section-heading">Mobile money and {asset}</h2>
      {cfg.sandbox && <p className="caption">Test network: no real mobile money moves, and the {asset} has no market value. A number ending 0000 is declined and one ending 9999 cannot be paid, to try the failures.</p>}
      {order ? (
        <OrderView asset={asset} order={order} busy={!!busy} onSimulate={simulate} onChange={() => { setOrder(null); setQuote(null); }} />
      ) : (
        <>
          <div role="tablist" aria-label="Direction" style={{ display: "flex", gap: 8 }}>
            <button role="tab" aria-selected={tab === "topup"} className={`btn btn-compact ${tab === "topup" ? "btn-primary" : "btn-secondary"}`} onClick={() => setTab("topup")}>Add funds</button>
            <button role="tab" aria-selected={tab === "cashout"} className={`btn btn-compact ${tab === "cashout" ? "btn-primary" : "btn-secondary"}`} onClick={() => setTab("cashout")}>Cash out</button>
          </div>
          <p className="small">
            {tab === "topup" ? `Pay with mobile money and the ${asset} arrives in your wallet.` : `Your wallet sends ${asset} to the charity and the mobile money arrives on your phone. You approve it with your passkey.`}
          </p>
          <label className="field">
            <span className="label">Amount of {asset}, in US dollars</span>
            <input className="input" inputMode="decimal" value={usd} onChange={(e) => setUsd(e.target.value)} />
          </label>
          <label className="field">
            <span className="label">Currency</span>
            <select className="input" value={currency} onChange={(e) => setCurrency(e.target.value)}>
              {cfg.currencies?.map((c) => <option key={c.code} value={c.code}>{c.code}</option>)}
            </select>
          </label>
          <label className="field">
            <span className="label">Mobile money number, with country code</span>
            <input className="input mono" type="tel" autoComplete="tel" placeholder="+254700000000" value={phone} onChange={(e) => setPhone(e.target.value)} />
          </label>
          {stale && <p className="status status-error" role="alert"><BlockIcon size={14} />The exchange rate is out of date, so orders are paused until the charity refreshes it.</p>}
          {quote && (
            <p className="small" aria-live="polite">
              {tab === "topup" ? "You pay" : "You receive"} <strong>{quote.local_amount} {quote.currency}</strong> for ${quote.usd} of {asset}
              {" "}(<span className="mono">{quote.units} {quote.denom}</span>) at {quote.rate} {quote.currency} per US dollar{quote.spread_bps ? `, including a ${(quote.spread_bps / 100).toFixed(2)}% charge` : ""}.
              {tab === "topup" ? "" : " A network fee is taken from your wallet as well."}
            </p>
          )}
          {quoteError && <p className="status status-error" role="alert"><BlockIcon size={14} />{quoteError}</p>}
          {error && <p className="status status-error" role="alert"><BlockIcon size={14} />{error}</p>}
          <button className="btn btn-primary btn-block" type="button" onClick={start} disabled={!!busy || !quote || phone.trim().length < 8} aria-busy={!!busy}>
            {busy || (tab === "topup" ? "Pay with mobile money" : "Cash out to mobile money")}
          </button>
          <p className="caption">Limits: ${cfg.min_usd} to ${cfg.max_usd} an order, ${cfg.donor_daily_usd} a day. The rate is fixed by the charity, not a market price.</p>
        </>
      )}
    </section>
  );
}
