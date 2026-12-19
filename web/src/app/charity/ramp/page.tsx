"use client";

// The charity's reserve wallet and mobile-money float for converting MEC, shown only for the test network and the sandbox partner.
// Nothing here moves real money. An admin makes the reserve, funds its address with test MEC, records the float, and can pause new orders.
// See docs/ramp.md.
import { useCallback, useEffect, useState } from "react";
import Link from "next/link";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { StaffGate } from "@/components/staff-gate";
import { staffCall, type StaffMember } from "@/lib/staff";
import { toMinor } from "@/lib/ramp-admin";

type RampStatus = {
  mode: string;
  sandbox: boolean;
  partner: string | null;
  reserve?: { address: string; paused: boolean; balance_units?: string; balance_usd?: string; denom?: string; token?: string; fee_denom?: string; fee_balance_units?: string };
  float: { currency: string; balance_minor: number; balance: string }[];
  open_orders: number;
};

const CURRENCIES = ["KES", "GHS", "ZMW", "TZS", "NGN", "UGX", "RWF", "XOF", "XAF"];
export default function RampPage() {
  return <StaffGate>{(staff, signOut) => <Ramp staff={staff} signOut={signOut} />}</StaffGate>;
}

function Ramp({ staff, signOut }: { staff: StaffMember; signOut: () => void }) {
  const admin = staff.role === "admin";
  const [s, setS] = useState<RampStatus | null>(null);
  const [off, setOff] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState("");
  const [currency, setCurrency] = useState("KES");
  const [amount, setAmount] = useState("");
  const [reason, setReason] = useState("");
  const [copied, setCopied] = useState(false);

  const reload = useCallback(async () => {
    try {
      setS(await staffCall<RampStatus>("/v1/ramp"));
      setOff(false);
    } catch (e) {
      // The API answers 404 when conversion is not switched on for this server.
      setOff(true);
      setS(null);
      setError(/not enabled/i.test((e as Error).message) ? "" : (e as Error).message);
    }
  }, []);
  useEffect(() => {
    reload();
  }, [reload]);

  async function act(label: string, path: string, body: unknown, done: string) {
    setBusy(label);
    setError("");
    setNotice("");
    try {
      await staffCall(path, "POST", body);
      setNotice(done);
      await reload();
      return true;
    } catch (e) {
      setError((e as Error).message);
      return false;
    } finally {
      setBusy("");
    }
  }

  async function adjust() {
    const delta = toMinor(amount, currency);
    if (delta === null) return setError("Type an amount like 1500 or 1500.50. Use a minus sign to record money taken out.");
    if (reason.trim().length < 3) return setError("Say why in a few words, so the change makes sense later.");
    if (await act("float", "/v1/ramp/float", { currency, delta_minor: delta, reason: reason.trim() }, `${delta > 0 ? "Added to" : "Taken from"} the ${currency} float.`)) {
      setAmount("");
      setReason("");
    }
  }

  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      setError("Copy did not work here. Select the address and copy it.");
    }
  }

  const testOnly = s && s.mode === "float" && s.sandbox;

  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <p className="small">
          <Link href="/charity" className="text-action">Dashboard</Link>
        </p>
        <h1 className="page-heading">Mobile money reserve</h1>
        <p className="support">
          The wallet and the float behind converting mobile money and MEC. Signed in as {staff.display_name}.{" "}
          <button type="button" className="text-action" onClick={signOut}>Sign out</button>
        </p>
      </div>

      {error && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          {error}
        </p>
      )}
      {notice && (
        <p className="status status-ok" role="status">
          <CheckIcon size={14} />
          {notice}
        </p>
      )}

      {off && !error && (
        <div className="panel stack-8">
          <p className="status">
            <InfoIcon size={14} />
            Conversion is not switched on for this server.
          </p>
          <p className="small">The operator turns it on in the server settings. Nothing is shown here until then.</p>
        </div>
      )}

      {s && !testOnly && (
        <div className="panel stack-8">
          <p className="status status-warn">
            <InfoIcon size={14} />
            This screen only runs the test network with the sandbox partner.
          </p>
          <p className="small">This server is set to {s.mode} mode{s.sandbox ? "" : " with sandbox off"}. Nothing can be changed from here.</p>
        </div>
      )}

      {s && testOnly && (
        <>
          <p className="status status-warn" style={{ margin: 0 }}>
            <InfoIcon size={14} />
            Test network and sandbox partner. No real money moves.
          </p>

          <section className="panel stack-16" aria-labelledby="reserve">
            <div className="panel-head">
              <h2 id="reserve" className="section-title">Reserve wallet</h2>
              {s.reserve && <span className={`badge ${s.reserve.paused ? "badge-warn" : "badge-ok"}`}>{s.reserve.paused ? "Paused" : "Open"}</span>}
            </div>
            {s.reserve ? (
              <div className="stack-8">
                <p className="row-value" style={{ textAlign: "left", fontSize: 24 }}>
                  {s.reserve.balance_usd !== undefined ? `$${s.reserve.balance_usd}` : "Balance unavailable"}
                </p>
                {s.reserve.balance_units !== undefined && <p className="small">{s.reserve.balance_units} {s.reserve.denom}</p>}
                {s.reserve.fee_denom && s.reserve.fee_balance_units !== undefined && (
                  <p className="small">{s.reserve.fee_balance_units} {s.reserve.fee_denom} for network fees: the {s.reserve.denom} cannot pay them, so keep some {s.reserve.fee_denom} here too. It also pays the fees it sponsors for donors, when that is switched on.</p>
                )}
                <p className="small">Send test {s.reserve.denom ?? "MEC"} to this address to fund top-ups. It pays out only to donors' own wallets.</p>
                <p className="mono" style={{ wordBreak: "break-all" }} data-testid="reserve-address">{s.reserve.address}</p>
                <div className="row" style={{ gap: 12, flexWrap: "wrap" }}>
                  <button type="button" className="btn btn-secondary" onClick={() => copy(s.reserve!.address)}>{copied ? "Copied" : "Copy address"}</button>
                  {admin && (
                    <button
                      type="button"
                      className="btn btn-secondary"
                      disabled={!!busy}
                      onClick={() => act("pause", "/v1/ramp/pause", { paused: !s.reserve!.paused }, s.reserve!.paused ? "New orders are open again." : "New orders are paused. Orders already moving will finish or be refunded.")}
                    >
                      {s.reserve.paused ? "Open new orders" : "Pause new orders"}
                    </button>
                  )}
                </div>
              </div>
            ) : (
              <div className="stack-8">
                <p className="small">There is no reserve wallet yet. Make it once, then send it test MEC.</p>
                {admin ? (
                  <button type="button" className="btn btn-primary" disabled={!!busy} onClick={() => act("reserve", "/v1/ramp/reserve", {}, "The reserve wallet is made. Send it test MEC.")}>
                    {busy === "reserve" ? "Making it" : "Make the reserve wallet"}
                  </button>
                ) : (
                  <p className="small">Only an administrator can make it.</p>
                )}
              </div>
            )}
          </section>

          <section className="panel stack-16" aria-labelledby="float">
            <div className="panel-head">
              <h2 id="float" className="section-title">Mobile money float</h2>
              <span className="small">{s.open_orders} open {s.open_orders === 1 ? "order" : "orders"}</span>
            </div>
            {s.float.length ? (
              <table className="table">
                <thead>
                  <tr><th>Currency</th><th>Float</th></tr>
                </thead>
                <tbody>
                  {s.float.map((f) => (
                    <tr key={f.currency}><td>{f.currency}</td><td>{f.balance}</td></tr>
                  ))}
                </tbody>
              </table>
            ) : (
              <p className="small">No float yet. Record an opening balance below to let donors cash out.</p>
            )}

            {admin ? (
              <div className="stack-16">
                <p className="small">Record the sandbox mobile-money account's real balance changes here. Money taken out cannot go below zero.</p>
                <div className="row" style={{ gap: 12, flexWrap: "wrap" }}>
                  <label className="field">
                    <span className="label">Currency</span>
                    <select className="input" value={currency} onChange={(e) => setCurrency(e.target.value)}>
                      {CURRENCIES.map((c) => <option key={c}>{c}</option>)}
                    </select>
                  </label>
                  <label className="field">
                    <span className="label">Amount (minus to take out)</span>
                    <input className="input" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} placeholder="1500.00" autoComplete="off" />
                  </label>
                </div>
                <label className="field">
                  <span className="label">Reason</span>
                  <input className="input" value={reason} onChange={(e) => setReason(e.target.value)} maxLength={200} placeholder="Opening balance for the sandbox" autoComplete="off" />
                </label>
                <div>
                  <button type="button" className="btn btn-primary" disabled={!!busy || !s.reserve} onClick={adjust}>
                    {busy === "float" ? "Saving" : "Record the change"}
                  </button>
                  {!s.reserve && <p className="small">Make the reserve wallet first.</p>}
                </div>
              </div>
            ) : (
              <p className="small">Only an administrator can change the float.</p>
            )}
          </section>
        </>
      )}
    </main>
  );
}
