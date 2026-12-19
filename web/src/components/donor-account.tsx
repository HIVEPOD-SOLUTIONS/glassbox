"use client";

// A donor's private account: sign in (or make one) with a passkey, an email code where programmes allow it, or recover access. Signed in, it
// shows the wallet the service made for them (address and balance), lets them pay a programme with one approval, lists their gifts with the
// tracking link of each, and manages how they sign in. See docs/donor-accounts.md.
import { useCallback, useEffect, useState } from "react";
import Link from "next/link";
import { API_BASE, get } from "@/lib/api";
import { donor, explain, passkeysSupported, trackingUrl, type DonorConfig, type DonorGift, type DonorMe, type PasskeyRow, type PendingPayment } from "@/lib/donor";
import { formatTs, formatUsd } from "@/lib/format";
import { BlockIcon, CheckIcon } from "@/components/icons";
import { PayFromWallet } from "@/components/donor-pay";
import { DonorRamp } from "@/components/donor-ramp";
import { NotifySettings } from "@/components/notify-settings";
import { donorTransport } from "@/lib/notify";
import { receiptText } from "@/lib/saved-links";

type Program = { id: string; description?: string };

// One transport for the page, so the settings do not reload on every render.
const donorNotify = donorTransport();

function ErrorLine({ text }: { text: string }) {
  if (!text) return null;
  return (
    <p className="status status-error" role="alert">
      <BlockIcon size={14} />
      {text}
    </p>
  );
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const [done, setDone] = useState(false);
  return (
    <button className="btn btn-secondary btn-compact" type="button" onClick={() => navigator.clipboard?.writeText(text).then(() => setDone(true), () => setDone(false))}>
      {done ? "Copied" : label}
    </button>
  );
}

/** The recovery code, shown once, with a box to tick before moving on. */
function RecoveryNotice({ code, onDone }: { code: string; onDone: () => void }) {
  const [ack, setAck] = useState(false);
  const download = () => {
    const blob = new Blob([`Glassbox account recovery code\n\n${code}\n\nKeep it somewhere private. It lets someone add a passkey to your account.\n`], { type: "text/plain" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = "glassbox-recovery-code.txt";
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  };
  return (
    <section className="panel stack-12" aria-labelledby="recovery-title">
      <h2 id="recovery-title" className="section-heading">Save your recovery code</h2>
      <p className="small">
        If you lose every device that holds your passkey, this code is how you get back in, to the same account and wallet. <strong>It is shown only once</strong>
        and we keep only a fingerprint of it. Write it down or save it in a password manager.
      </p>
      <input className="input mono" readOnly value={code} onFocus={(e) => e.currentTarget.select()} aria-label="Recovery code" />
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        <CopyButton text={code} label="Copy code" />
        <button className="btn btn-secondary btn-compact" type="button" onClick={download}>Download</button>
      </div>
      <label className="field" style={{ flexDirection: "row", gap: 8, alignItems: "center" }}>
        <input type="checkbox" checked={ack} onChange={(e) => setAck(e.target.checked)} />
        <span>I have saved my recovery code</span>
      </label>
      <button className="btn btn-primary btn-block" type="button" disabled={!ack} onClick={onDone}>Continue to my account</button>
    </section>
  );
}

// ---- signed out ----

function SignedOut({ config, onOpened }: { config: DonorConfig; onOpened: (recoveryCode?: string) => void }) {
  const [name, setName] = useState("");
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [mode, setMode] = useState<"main" | "email" | "recover">("main");
  const supported = passkeysSupported();

  async function run(label: string, fn: () => Promise<{ recovery_code?: string }>) {
    setError("");
    setBusy(label);
    try {
      const r = await fn();
      onOpened(r.recovery_code);
    } catch (e) {
      setError(explain(e));
    }
    setBusy("");
  }

  if (mode === "email") return <EmailSignIn config={config} onOpened={onOpened} onBack={() => setMode("main")} />;
  if (mode === "recover") return <Recover onOpened={onOpened} onBack={() => setMode("main")} />;

  return (
    <div className="stack-16">
      <section className="panel stack-12" aria-labelledby="signin-title">
        <h2 id="signin-title" className="section-heading">Sign in</h2>
        <p className="small">Use the passkey on this device. No password, and nothing to type.</p>
        <button className="btn btn-primary btn-block" type="button" onClick={() => run("Waiting for your passkey", donor.signIn)} disabled={!supported || !!busy} aria-busy={!!busy}>
          {busy === "Waiting for your passkey" ? busy : "Sign in with a passkey"}
        </button>
      </section>

      <section className="panel stack-12" aria-labelledby="create-title">
        <h2 id="create-title" className="section-heading">Create an account</h2>
        <p className="small">
          An account keeps your gifts in one place and gives you a wallet. It needs no email and no personal details: your passkey is the key, and the
          public record never names you.
        </p>
        <label className="field">
          <span className="label">A name for yourself (optional, only you see it)</span>
          <input className="input" value={name} maxLength={60} onChange={(e) => setName(e.target.value)} autoComplete="off" />
        </label>
        <button className="btn btn-primary btn-block" type="button" onClick={() => run("Creating your account", () => donor.signUp(name, "This device"))} disabled={!supported || !!busy} aria-busy={!!busy}>
          {busy === "Creating your account" ? busy : "Create an account with a passkey"}
        </button>
        {!supported && <p className="caption">This browser cannot make a passkey. Try a recent Chrome, Safari, Edge or Firefox.</p>}
      </section>

      <ErrorLine text={error} />
      <div style={{ display: "flex", gap: 16, flexWrap: "wrap" }}>
        {config.email_codes && <button className="text-action" type="button" onClick={() => setMode("email")}>Use an email code instead</button>}
        <button className="text-action" type="button" onClick={() => setMode("recover")}>Lost your passkey?</button>
      </div>
    </div>
  );
}

function EmailSignIn({ config, onOpened, onBack }: { config: DonorConfig; onOpened: (recoveryCode?: string) => void; onBack: () => void }) {
  const [creating, setCreating] = useState(false);
  const [email, setEmail] = useState("");
  const [name, setName] = useState("");
  const [code, setCode] = useState("");
  const [sent, setSent] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function start() {
    setError("");
    setBusy(true);
    try {
      await (creating ? donor.emailSignUpStart(email, name) : donor.emailSignInStart(email));
      setSent(true);
    } catch (e) {
      setError(explain(e));
    }
    setBusy(false);
  }
  async function finish() {
    setError("");
    setBusy(true);
    try {
      const r = await (creating ? donor.emailSignUpFinish(email, code) : donor.emailSignInFinish(email, code));
      onOpened(r.recovery_code);
    } catch (e) {
      setError(explain(e));
    }
    setBusy(false);
  }

  return (
    <section className="panel stack-12" aria-labelledby="email-title">
      <h2 id="email-title" className="section-heading">{creating ? "Create an account with email" : "Sign in with an email code"}</h2>
      {creating && (
        <p className="small">
          An account with only an email can pay the programmes that accept email codes{config.email_programs?.length ? ` (${config.email_programs.join(", ")})` : ""}. Add a passkey
          later to pay any programme.
        </p>
      )}
      <label className="field">
        <span className="label">Email address</span>
        <input className="input" type="email" autoComplete="email" value={email} onChange={(e) => { setEmail(e.target.value); setSent(false); }} />
      </label>
      {creating && (
        <label className="field">
          <span className="label">A name for yourself (optional)</span>
          <input className="input" value={name} maxLength={60} onChange={(e) => setName(e.target.value)} autoComplete="off" />
        </label>
      )}
      {!sent ? (
        <button className="btn btn-primary btn-block" type="button" onClick={start} disabled={busy || !email.includes("@")} aria-busy={busy}>
          {busy ? "Sending" : "Email me a code"}
        </button>
      ) : (
        <>
          <p className="small">If that address can be used, a code is on its way. It works for 10 minutes.</p>
          <label className="field">
            <span className="label">Code</span>
            <input className="input mono" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ""))} />
          </label>
          <button className="btn btn-primary btn-block" type="button" onClick={finish} disabled={busy || code.length !== 6} aria-busy={busy}>
            {busy ? "Checking" : creating ? "Create my account" : "Sign in"}
          </button>
        </>
      )}
      <ErrorLine text={error} />
      <div style={{ display: "flex", gap: 16, flexWrap: "wrap" }}>
        {config.email_signup && <button className="text-action" type="button" onClick={() => { setCreating(!creating); setSent(false); setCode(""); }}>{creating ? "I already have an account" : "Create an account with only an email"}</button>}
        <button className="text-action" type="button" onClick={onBack}>Back</button>
      </div>
    </section>
  );
}

function Recover({ onOpened, onBack }: { onOpened: (recoveryCode?: string) => void; onBack: () => void }) {
  const [how, setHow] = useState<"code" | "payment">("code");
  const [code, setCode] = useState("");
  const [ref, setRef] = useState("");
  const [amount, setAmount] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function go() {
    setError("");
    setBusy(true);
    try {
      const r = how === "code" ? await donor.recoverWithCode(code, "New device") : await donor.recoverWithPayment(ref, Number(amount), "New device");
      onOpened(r.recovery_code);
    } catch (e) {
      setError(explain(e));
    }
    setBusy(false);
  }

  return (
    <section className="panel stack-12" aria-labelledby="recover-title">
      <h2 id="recover-title" className="section-heading">Get back into your account</h2>
      <p className="small">
        Most passkeys sync through iCloud, Google or a password manager, so signing in on your new device often just works. If it does not, add a new passkey here.
        You will be asked to create it on this device.
      </p>
      <div role="radiogroup" aria-label="How to recover" style={{ display: "flex", gap: 16, flexWrap: "wrap" }}>
        <label><input type="radio" name="how" checked={how === "code"} onChange={() => setHow("code")} /> My recovery code</label>
        <label><input type="radio" name="how" checked={how === "payment"} onChange={() => setHow("payment")} /> A gift&rsquo;s payment reference</label>
      </div>
      {how === "code" ? (
        <label className="field">
          <span className="label">Recovery code</span>
          <input className="input mono" value={code} onChange={(e) => setCode(e.target.value)} placeholder="GBX-XXXXX-XXXXX-XXXXX-XXXXX" autoComplete="off" spellCheck={false} />
        </label>
      ) : (
        <>
          <p className="caption">
            The reference is the chain transaction hash of a gift you made from your account, as it appears on your wallet or bank receipt, with the amount you gave in US dollars.
            This works only while your wallet is empty; if it holds money, use your recovery code.
          </p>
          <label className="field">
            <span className="label">Payment reference</span>
            <input className="input mono" value={ref} onChange={(e) => setRef(e.target.value)} autoComplete="off" spellCheck={false} />
          </label>
          <label className="field">
            <span className="label">Amount (US dollars)</span>
            <input className="input" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} />
          </label>
        </>
      )}
      <button className="btn btn-primary btn-block" type="button" onClick={go} disabled={busy || (how === "code" ? code.trim() === "" : ref.trim() === "" || !(Number(amount) > 0))} aria-busy={busy}>
        {busy ? "Waiting for your passkey" : "Add a passkey to my account"}
      </button>
      <ErrorLine text={error} />
      <button className="text-action" type="button" onClick={onBack}>Back</button>
    </section>
  );
}

// ---- signed in ----

function WalletCard({ me, onRefresh, refreshing }: { me: DonorMe; onRefresh: () => void; refreshing: boolean }) {
  const w = me.wallet;
  return (
    <section className="panel stack-12" aria-labelledby="wallet-title">
      <div className="panel-head">
        <h2 id="wallet-title" className="section-heading">Your wallet</h2>
        <button className="btn btn-secondary btn-compact" type="button" onClick={onRefresh} disabled={refreshing} aria-busy={refreshing}>{refreshing ? "Checking" : "Refresh"}</button>
      </div>
      {w.balance_units !== undefined ? (
        <p>
          <span className="num" style={{ fontSize: "1.6rem", fontWeight: 600 }}>{formatUsd(Number(w.balance_usd ?? "0"))}</span>{" "}
          <span className="caption mono">{w.balance_units} {w.denom}</span>
          {w.fee_denom && w.fee_balance_units !== undefined && !w.fee_granted && <span className="caption mono"> · {w.fee_balance_units} {w.fee_denom} for fees</span>}
          {w.fee_granted && <span className="caption"> · network fees covered by the charity</span>}
        </p>
      ) : (
        <p className="small">{w.balance_error ?? "The balance is not available right now."}</p>
      )}
      <div className="stack-8">
        <span className="label">Wallet address</span>
        <input className="input mono" readOnly value={w.address} onFocus={(e) => e.currentTarget.select()} aria-label="Wallet address" />
        <CopyButton text={w.address} label="Copy address" />
      </div>
      <p className="caption">
        Send {w.denom ?? "MEC"} to this address from any wallet or exchange to fund it. It can only pay into this charity&rsquo;s treasury, and only when you approve a gift.
        {w.fee_units ? ` Each gift also costs a network fee of ${w.fee_units} ${w.fee_denom ?? w.denom}.` : ""}
        {w.fee_denom ? ` The fee is paid in ${w.fee_denom}, not in ${w.denom}.` : ""}
        {w.fee_sponsored === "grant" ? ` The charity covers that fee for your wallet, so you only need ${w.denom}.` : ""}
        {w.fee_sponsored === "drip" ? ` The charity sends your wallet a little ${w.fee_denom} when it runs short, so you only need ${w.denom}.` : ""}
        {w.fee_denom && !w.fee_sponsored ? ` The wallet needs a little of both.` : ""} The wallet&rsquo;s key is kept sealed by the service, which holds this money
        for you: keep to test amounts while this runs on a test network.
      </p>
    </section>
  );
}

function PayCard({ me, programs, onPaid }: { me: DonorMe; programs: Program[]; onPaid: () => void }) {
  const [program, setProgram] = useState("");
  const [amount, setAmount] = useState("10");
  useEffect(() => {
    if (!program && programs.length) setProgram(programs[0].id);
  }, [programs, program]);
  const n = Number(amount);
  const emailOnly = me.passkeys === 0;
  const allowed = new Set(me.email_codes.programs);
  const offered = emailOnly ? programs.filter((p) => allowed.has(p.id)) : programs;
  return (
    <section className="panel stack-12" aria-labelledby="pay-title">
      <h2 id="pay-title" className="section-heading">Give from your wallet</h2>
      {offered.length === 0 ? (
        <p className="small">
          {emailOnly ? "No programme accepts email codes for approval right now. Add a passkey to your account below to give." : "No programme is accepting gifts right now."}
        </p>
      ) : (
        <>
          <label className="field">
            <span className="label">Programme</span>
            <select className="input" value={program} onChange={(e) => setProgram(e.target.value)}>
              {offered.map((p) => <option key={p.id} value={p.id}>{p.id}</option>)}
            </select>
          </label>
          <label className="field">
            <span className="label">Amount (US dollars)</span>
            <input className="input" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} />
          </label>
          <PayFromWallet program={program} amountUsd={Number.isFinite(n) ? n : 0} onPaid={onPaid} />
        </>
      )}
    </section>
  );
}

function GiftsCard({ refreshKey }: { refreshKey: number }) {
  const [gifts, setGifts] = useState<DonorGift[] | null>(null);
  const [pending, setPending] = useState<PendingPayment[]>([]);
  const [claim, setClaim] = useState("");
  const [error, setError] = useState("");
  const [note, setNote] = useState("");

  const load = useCallback(async () => {
    try {
      const r = await donor.gifts();
      setGifts(r.gifts);
      setPending(r.pending);
    } catch (e) {
      setError(explain(e));
    }
  }, []);
  useEffect(() => { load(); }, [load, refreshKey]);

  async function add() {
    setError("");
    setNote("");
    try {
      await donor.claim(claim);
      setClaim("");
      setNote("Added to your account.");
      await load();
    } catch (e) {
      setError(explain(e));
    }
  }
  function download(g: DonorGift) {
    const blob = new Blob([receiptText({ url: trackingUrl(g.tracking_token ?? ""), program: g.program, amount: formatUsd(Number(g.amount)), txHash: g.tx_hash, at: g.at })], { type: "text/plain" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = `glassbox-receipt-${g.donation_id.slice(-8)}.txt`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  }

  return (
    <section className="panel stack-12" aria-labelledby="gifts-title">
      <h2 id="gifts-title" className="section-heading">Your gifts</h2>
      {pending.length > 0 && (
        <ul className="rows" aria-label="Payments not recorded yet">
          {pending.map((p) => (
            <li key={p.id} className="row">
              <div className="row-main">
                <p className="row-title">{formatUsd(Number(p.amount))} to {p.program}</p>
                <p className="caption">{p.status === "failed" ? "Did not go through; nothing left your wallet." : p.status === "needs_review" ? "The charity is looking at this payment." : "Being confirmed on the chain."}</p>
              </div>
            </li>
          ))}
        </ul>
      )}
      {gifts === null ? (
        <p className="small">Loading.</p>
      ) : gifts.length === 0 ? (
        <p className="small">No gifts yet. Fund your wallet and give above, or add a gift you made earlier below.</p>
      ) : (
        <ul className="rows" aria-label="Your gifts">
          {gifts.map((g) => (
            <li key={g.donation_id} className="row" style={{ flexWrap: "wrap" }}>
              <div className="row-main">
                <p className="row-title">{formatUsd(Number(g.amount))} to {g.program}</p>
                <p className="caption">{formatTs(g.at)}</p>
              </div>
              {g.tracking_token && (
                <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
                  <Link className="btn btn-secondary btn-compact" href={`/track/${g.tracking_token}`}>Where it went</Link>
                  <CopyLink token={g.tracking_token} />
                  <button className="btn btn-secondary btn-compact" type="button" onClick={() => download(g)}>Receipt</button>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
      <div className="stack-8">
        <h3 className="label">Add a gift you made without an account</h3>
        <label className="field">
          <span className="label">Its tracking link or code</span>
          <input className="input mono" value={claim} onChange={(e) => setClaim(e.target.value)} placeholder="trk_…" autoComplete="off" />
        </label>
        <button className="btn btn-secondary btn-compact" type="button" onClick={add} disabled={claim.trim() === ""}>Add to my account</button>
        {note && <p className="status status-ok"><CheckIcon />{note}</p>}
        <ErrorLine text={error} />
      </div>
    </section>
  );
}

function CopyLink({ token }: { token: string }) {
  const [done, setDone] = useState(false);
  return (
    <button className="btn btn-secondary btn-compact" type="button" onClick={() => navigator.clipboard?.writeText(trackingUrl(token)).then(() => setDone(true), () => setDone(false))}>
      {done ? "Copied" : "Copy link"}
    </button>
  );
}

function SecurityCard({ me, onChanged }: { me: DonorMe; onChanged: () => void }) {
  const [keys, setKeys] = useState<PasskeyRow[]>([]);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const [newCode, setNewCode] = useState("");
  const [email, setEmail] = useState("");
  const [emailSent, setEmailSent] = useState(false);
  const [emailCode, setEmailCode] = useState("");
  const [note, setNote] = useState("");
  // The notice switches flip at once and are put back if saving fails, rather than waiting for the account to reload.
  const [notices, setNotices] = useState({ receipt: me.notices?.receipt ?? false, used: me.notices?.used ?? false });
  useEffect(() => setNotices({ receipt: me.notices?.receipt ?? false, used: me.notices?.used ?? false }), [me.notices?.receipt, me.notices?.used]);

  const load = useCallback(() => { donor.passkeys().then(setKeys, () => setKeys([])); }, []);
  useEffect(load, [load]);

  async function act(label: string, fn: () => Promise<void>) {
    setError("");
    setNote("");
    setBusy(label);
    try {
      await fn();
    } catch (e) {
      setError(explain(e));
    }
    setBusy("");
  }

  return (
    <section className="panel stack-16" aria-labelledby="security-title">
      <h2 id="security-title" className="section-heading">How you sign in</h2>

      <div className="stack-8">
        <h3 className="label">Passkeys</h3>
        {keys.length === 0 ? <p className="small">None yet. Add one to pay any programme and to sign in without an email code.</p> : (
          <ul className="rows" aria-label="Your passkeys">
            {keys.map((k) => (
              <li key={k.id} className="row" style={{ flexWrap: "wrap" }}>
                <div className="row-main">
                  <p className="row-title">{k.name}</p>
                  <p className="caption">Added {formatTs(k.created_at)}{k.last_used_at ? `, last used ${formatTs(k.last_used_at)}` : ""}</p>
                </div>
                <button className="btn btn-secondary btn-compact" type="button" disabled={!!busy}
                  onClick={() => act("remove", async () => { await donor.removePasskey(k.id); load(); onChanged(); })}>Remove</button>
              </li>
            ))}
          </ul>
        )}
        <button className="btn btn-secondary btn-compact" type="button" disabled={!!busy || !passkeysSupported()}
          onClick={() => act("add", async () => { await donor.addPasskey(`Passkey ${keys.length + 1}`); load(); onChanged(); })}>
          {busy === "add" ? "Waiting for your passkey" : "Add a passkey on this device"}
        </button>
        <p className="caption">Add one on each device you use, so losing one never locks you out.</p>
      </div>

      <div className="stack-8">
        <h3 className="label">Recovery code</h3>
        <p className="small">
          {me.has_recovery_code ? "You have a recovery code. It is not shown again." : "You have no recovery code."} Making a new one stops the old one working.
        </p>
        {newCode ? (
          <>
            <input className="input mono" readOnly value={newCode} onFocus={(e) => e.currentTarget.select()} aria-label="New recovery code" />
            <CopyButton text={newCode} label="Copy code" />
            <p className="caption">Save it now. It is shown only once.</p>
          </>
        ) : (
          <button className="btn btn-secondary btn-compact" type="button" disabled={!!busy} onClick={() => act("code", async () => { setNewCode((await donor.newRecoveryCode()).recovery_code); onChanged(); })}>
            Make a new recovery code
          </button>
        )}
      </div>

      {me.email_codes.available && (
        <div className="stack-8">
          <h3 className="label">Email (optional)</h3>
          <p className="small">
            {me.email_verified ? <>Verified: <span className="mono">{me.email}</span>. You can sign in with a code sent here, and we tell this address if it is ever changed.</> : "Add an address to sign in with an emailed code. It is kept sealed and never shown on the public record."}
          </p>
          <label className="field">
            <span className="label">{me.email_verified ? "Change to" : "Email address"}</span>
            <input className="input" type="email" autoComplete="email" value={email} onChange={(e) => { setEmail(e.target.value); setEmailSent(false); }} />
          </label>
          {!emailSent ? (
            <button className="btn btn-secondary btn-compact" type="button" disabled={!!busy || !email.includes("@")}
              onClick={() => act("email", async () => { await donor.emailStart(email); setEmailSent(true); })}>Send a code to this address</button>
          ) : (
            <>
              <label className="field">
                <span className="label">Code</span>
                <input className="input mono" inputMode="numeric" maxLength={6} value={emailCode} onChange={(e) => setEmailCode(e.target.value.replace(/\D/g, ""))} />
              </label>
              <button className="btn btn-primary btn-compact" type="button" disabled={!!busy || emailCode.length !== 6}
                onClick={() => act("verify", async () => { await donor.emailVerify(emailCode); setEmail(""); setEmailCode(""); setEmailSent(false); setNote("Email saved."); onChanged(); })}>Confirm</button>
            </>
          )}
          {me.email_verified && (
            <button className="btn btn-secondary btn-compact" type="button" disabled={!!busy}
              onClick={() => act("rm", async () => { await donor.emailRemove(); setNote("Email removed."); onChanged(); })}>Remove email</button>
          )}
        </div>
      )}

      {me.email_codes.available && me.email_verified && me.notices && (
        <div className="stack-8">
          <h3 className="label">Email notices</h3>
          <p className="small">
            Off unless you turn them on. They go only to your verified address, and never name anyone we help. Each message gives an amount, a programme and the private link to your gift.
          </p>
          {([
            ["receipt", "A receipt when a gift is recorded"],
            ["used", "A note when a payout draws on my gift"],
          ] as const).map(([key, label]) => (
            <label key={key} className="field" style={{ flexDirection: "row", gap: 8, alignItems: "center" }}>
              <input
                type="checkbox"
                checked={notices[key]}
                onChange={(e) => {
                  const on = e.target.checked;
                  setNotices((n) => ({ ...n, [key]: on }));
                  act(`notice-${key}`, async () => {
                    try {
                      await donor.setNotices({ [key]: on });
                    } catch (err) {
                      setNotices((n) => ({ ...n, [key]: !on }));
                      throw err;
                    }
                    setNote("Saved.");
                    onChanged();
                  });
                }}
              />
              <span>{label}</span>
            </label>
          ))}
        </div>
      )}
      <NotifySettings transport={donorNotify} title="Notifications by email, text and browser" />
      {note && <p className="status status-ok"><CheckIcon />{note}</p>}
      <ErrorLine text={error} />
    </section>
  );
}

function Profile({ me, onChanged, onSignOut }: { me: DonorMe; onChanged: () => Promise<void>; onSignOut: () => void }) {
  const [programs, setPrograms] = useState<Program[]>([]);
  const [refreshing, setRefreshing] = useState(false);
  const [giftsKey, setGiftsKey] = useState(0);

  useEffect(() => { get<Program[]>(API_BASE, "/v1/programs").then((p) => setPrograms(p ?? [])); }, []);

  async function refresh() {
    setRefreshing(true);
    await onChanged();
    setRefreshing(false);
  }

  return (
    <div className="stack-16">
      <div className="panel-head">
        <p className="small">Signed in as <strong>{me.display_name}</strong></p>
        <button className="btn btn-secondary btn-compact" type="button" onClick={onSignOut}>Sign out</button>
      </div>
      <WalletCard me={me} onRefresh={refresh} refreshing={refreshing} />
      <DonorRamp onChanged={() => { onChanged(); }} />
      <PayCard me={me} programs={programs} onPaid={() => { setGiftsKey((k) => k + 1); onChanged(); }} />
      <GiftsCard refreshKey={giftsKey} />
      <SecurityCard me={me} onChanged={() => { onChanged(); }} />
    </div>
  );
}

export function DonorAccount() {
  const [config, setConfig] = useState<DonorConfig | null | undefined>(undefined);
  const [me, setMe] = useState<DonorMe | null | undefined>(undefined);
  const [recovery, setRecovery] = useState("");

  const loadMe = useCallback(async () => {
    try {
      setMe(await donor.me());
    } catch {
      setMe(null);
    }
  }, []);

  useEffect(() => {
    donor.config().then(
      (c) => {
        setConfig(c);
        if (c.enabled) loadMe();
      },
      () => setConfig(null),
    );
  }, [loadMe]);

  async function opened(recoveryCode?: string) {
    if (recoveryCode) setRecovery(recoveryCode);
    await loadMe();
  }
  async function signOut() {
    await donor.logout().catch(() => undefined);
    setMe(null);
  }

  if (config === undefined) return <p className="small" role="status">Loading.</p>;
  if (!config) return <p className="status status-error" role="alert"><BlockIcon size={14} />Could not reach the Glassbox service. Try again in a moment.</p>;
  if (!config.enabled) return <p className="panel small">Donor accounts are not switched on for this charity yet. You can still give from the Donate page.</p>;
  if (recovery) return <RecoveryNotice code={recovery} onDone={() => setRecovery("")} />;
  if (me === undefined) return <p className="small" role="status">Loading.</p>;
  if (!me) return <SignedOut config={config} onOpened={opened} />;
  return <Profile me={me} onChanged={loadMe} onSignOut={signOut} />;
}
