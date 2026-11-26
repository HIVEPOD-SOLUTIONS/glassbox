"use client";

// Read a delegation token and try a request against it, entirely in this browser. A token is a
// bearer credential, so nothing here is sent anywhere: the Rust delegation crate runs as WASM.
import { useEffect, useState } from "react";
import { getCharity } from "@/lib/api";
import { loadDelegation } from "@/lib/wasm-verifier";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

type Inspected = {
  ok: boolean;
  error?: string;
  token_hash?: string;
  signature?: { valid: boolean | null; error?: string };
  summary?: { agent: string | null; tools: string[]; expires: string | null; per_tx_cents: number | null; per_period_cents: number | null; moves_money: boolean };
  attenuations?: number;
};
type Verdict = { ok: boolean; allowed?: boolean; failed_check?: string; error?: string | null; agent?: string };

const usd = (c: number | null | undefined) => (c == null ? "no cap" : `$${(c / 100).toLocaleString("en-US", { minimumFractionDigits: 2 })}`);

export function TokenInspector() {
  const [token, setToken] = useState("");
  const [root, setRoot] = useState("");
  const [info, setInfo] = useState<Inspected | null>(null);
  const [verdict, setVerdict] = useState<Verdict | null>(null);
  const [tool, setTool] = useState("treasury.pay");
  const [amount, setAmount] = useState("100");
  const [approved, setApproved] = useState(true);
  const [verified, setVerified] = useState(true);
  const [unavailable, setUnavailable] = useState(false);

  useEffect(() => void getCharity().then((c) => c && setRoot((r) => r || c.root_did)), []);

  async function inspect() {
    setVerdict(null);
    const d = await loadDelegation();
    if (!d) return setUnavailable(true);
    setInfo(JSON.parse(d.inspectToken(token, root.trim())) as Inspected);
  }

  async function authorize() {
    const d = await loadDelegation();
    if (!d) return;
    const cents = Math.round(Number(amount) * 100);
    const req = { tool, now_unix: Math.floor(Date.now() / 1000), amount_cents: cents, period_total_cents: cents, approval_valid: approved, recipient_verified: verified };
    setVerdict(JSON.parse(d.authorizeToken(token, root.trim(), JSON.stringify(req))) as Verdict);
  }

  const sig = info?.signature;
  return (
    <section className="panel stack-16" aria-labelledby="inspect">
      <div className="stack-8">
        <h2 id="inspect" className="section-heading">Inspect a delegation token</h2>
        <p className="small">Paste a token to see what it grants and whether the charity key signed it, then try a request against the same checks the gateway runs. The token never leaves this page.</p>
      </div>
      <label className="field">
        <span className="label">Token (base64)</span>
        <textarea className="textarea mono" style={{ minHeight: 96 }} value={token} onChange={(e) => (setToken(e.target.value), setInfo(null), setVerdict(null))} />
      </label>
      <label className="field">
        <span className="label">Charity root key</span>
        <input className="input mono" value={root} onChange={(e) => setRoot(e.target.value)} placeholder="did:key:z…" />
      </label>
      <button className="btn btn-primary btn-block" onClick={inspect} disabled={!token.trim() || !root.trim()}>
        Inspect
      </button>
      {unavailable && (
        <p className="status status-quiet">
          <ClockIcon />
          The delegation module could not be loaded in this browser.
        </p>
      )}

      {info && !info.ok && (
        <p className="status status-error">
          <BlockIcon />
          {info.error}
        </p>
      )}
      {info?.ok && info.summary && (
        <div className="stack-8 fade-in" role="status">
          <p className={`status ${sig?.valid === true ? "status-ok" : sig?.valid === false ? "status-error" : "status-quiet"}`}>
            {sig?.valid === true ? <CheckIcon /> : sig?.valid === false ? <BlockIcon /> : <ClockIcon />}
            {sig?.valid === true ? "Signed by the charity root key" : sig?.valid === false ? "Not signed by this root key" : (sig?.error ?? "Signature not checked")}
          </p>
          <p className="small">Agent <span className="mono">{info.summary.agent}</span></p>
          <p className="small">Tools: {info.summary.tools.join(", ") || "none"}</p>
          <p className="small num">
            Expires {info.summary.expires ?? "never"}
            {info.summary.moves_money && `. Up to ${usd(info.summary.per_tx_cents)} per payout and ${usd(info.summary.per_period_cents)} per period.`}
            {info.attenuations ? ` Narrowed ${info.attenuations} time${info.attenuations > 1 ? "s" : ""} after issue.` : ""}
          </p>
          <p className="caption mono">{info.token_hash}</p>

          <div className="stack-8" style={{ marginTop: 8 }}>
            <p className="label">Try a request</p>
            <input className="input mono" value={tool} onChange={(e) => setTool(e.target.value)} aria-label="Tool" />
            <input className="input" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} aria-label="Amount in dollars" />
            <label className="small"><input type="checkbox" checked={approved} onChange={(e) => setApproved(e.target.checked)} /> A valid approval exists</label>
            <label className="small"><input type="checkbox" checked={verified} onChange={(e) => setVerified(e.target.checked)} /> The recipient is verified</label>
            <button className="btn btn-secondary" onClick={authorize}>Authorize</button>
            {verdict && (
              <p className={`status ${verdict.allowed ? "status-ok" : "status-error"}`}>
                {verdict.allowed ? <CheckIcon /> : <BlockIcon />}
                {verdict.ok ? (verdict.allowed ? "Allowed" : `Refused: ${verdict.failed_check}`) : verdict.error}
              </p>
            )}
          </div>
        </div>
      )}
    </section>
  );
}
