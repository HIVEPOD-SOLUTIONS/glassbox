"use client";

// Recipient flow: describe situation -> confirm facts -> see what the published rule says.
// The intake agent is not connected yet, so facts are entered directly in step 2.
// Details go to the API, the applicant confirms them, and the published rule decides.
import { useEffect, useState } from "react";
import Link from "next/link";
import type { RentFacts } from "@/lib/rules";
import { getCharity, getPrograms, getRules, send, type Decision, type Program, type PublishedRule } from "@/lib/api";
import { formatUsd, splitUsd } from "@/lib/format";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";
import { DecisionAudit } from "@/components/decision-audit";
import { RuleAudit } from "@/components/rule-audit";

type Step = "describe" | "confirm" | "result";

const FIELDS: { key: keyof RentFacts; label: string; hint: string; integer?: boolean; min: number }[] = [
  { key: "monthly_income_usd", label: "Monthly household income (USD)", hint: "All income, before rent", min: 0 },
  { key: "arrears_months", label: "Months behind on rent", hint: "Whole months", integer: true, min: 0 },
  { key: "arrears_usd", label: "Rent owed (USD)", hint: "Total you are behind", min: 0 },
  { key: "household_size", label: "People in your household", hint: "Including you", integer: true, min: 1 },
];

export default function ApplyPage() {
  const [step, setStep] = useState<Step>("describe");
  const [story, setStory] = useState("");
  const [values, setValues] = useState<Record<keyof RentFacts, string>>({
    monthly_income_usd: "",
    arrears_months: "",
    arrears_usd: "",
    household_size: "",
  });
  const [errors, setErrors] = useState<Partial<Record<keyof RentFacts, string>>>({});
  const [outcome, setOutcome] = useState<Decision | null>(null);
  const [program, setProgram] = useState<Program | null>(null);
  const [rule, setRule] = useState<PublishedRule | null>(null);
  const [busy, setBusy] = useState(false);
  const [apiError, setApiError] = useState("");
  const [session, setSession] = useState<{ id: string; token: string } | null>(null);
  const [confirmed, setConfirmed] = useState<RentFacts | null>(null);
  // Only asked for when this deployment pays on chain; an address is optional even then.
  const [chainPayouts, setChainPayouts] = useState(false);
  const [wallet, setWallet] = useState("");
  const [walletError, setWalletError] = useState("");
  const [appealed, setAppealed] = useState(false);

  useEffect(() => {
    getPrograms().then((p) => setProgram(p?.[0] ?? null));
    getRules().then((rs) => setRule(rs?.find((x) => x.in_effect) ?? rs?.find((x) => x.status === "published" && !x.scheduled) ?? null));
    getCharity().then((c) => setChainPayouts(c?.chain_payouts === true));
  }, []);

  async function appeal() {
    if (!session) return;
    setBusy(true);
    try {
      await send(`/v1/applications/${session.id}/appeal`, { reason: story }, { "X-Access-Token": session.token });
      setAppealed(true);
    } catch (e) {
      setApiError((e as Error).message);
    }
    setBusy(false);
  }

  async function confirm() {
    const next: Partial<Record<keyof RentFacts, string>> = {};
    const facts = {} as RentFacts;
    for (const f of FIELDS) {
      const raw = values[f.key].trim();
      const n = Number(raw);
      if (raw === "" || !Number.isFinite(n)) next[f.key] = "Enter a number";
      else if (n < f.min) next[f.key] = `Must be ${f.min} or more`;
      else if (f.integer && !Number.isInteger(n)) next[f.key] = "Enter a whole number";
      else facts[f.key] = n;
    }
    setErrors(next);
    const address = wallet.trim();
    const badAddress = address !== "" && !(address.length <= 128 && /^[a-z0-9]{1,83}1[a-z0-9]{6,}$/.test(address));
    setWalletError(badAddress ? "That does not look like a wallet address: lowercase letters and digits only, no spaces." : "");
    if (Object.keys(next).length || badAddress) return;
    if (!program) return setApiError("No programme is accepting applications right now.");
    setApiError("");
    setBusy(true);
    try {
      const app = await send<{ id: string; access_token: string }>("/v1/applications", { program: program.id, channel: "web", facts, ...(address ? { payout_address: address } : {}) });
      const auth = { "X-Access-Token": app.access_token };
      await send(`/v1/applications/${app.id}/confirm`, { facts }, auth);
      setOutcome(await send<Decision>(`/v1/evaluate/${app.id}`, {}, auth));
      setSession({ id: app.id, token: app.access_token });
      setConfirmed(facts);
      setStep("result");
    } catch (e) {
      setApiError((e as Error).message);
    }
    setBusy(false);
  }

  return (
    <main className="col stack-24" style={{ maxWidth: 420 + 48, paddingTop: 16 }}>
      {step === "describe" && (
        <section className="stack-16 fade-in">
          <div className="stack-8">
            <h1 className="page-heading">Emergency rent support</h1>
            <p className="support">Tell us what is happening. You will check every detail before anything is decided.</p>
          </div>
          <label className="field">
            <span className="label">Your situation</span>
            <textarea
              className="textarea"
              value={story}
              onChange={(e) => setStory(e.target.value)}
              placeholder="For example: I am two months behind on rent after losing shifts at work."
            />
          </label>
          <button className="btn btn-primary btn-block" onClick={() => setStep("confirm")}>
            Continue
          </button>
          <p className="caption">
            Do not include ID numbers or bank details. Your name and phone stay private and never appear on the public log.
          </p>
        </section>
      )}

      {step === "confirm" && (
        <section className="stack-16 fade-in">
          <div className="stack-8">
            <h1 className="page-heading">Check your details</h1>
            <p className="support">The rule uses only these facts. Correct anything that is wrong.</p>
          </div>
          <p className="notice">
            <InfoIcon />
            <span>The intake assistant is not connected yet, so please fill these in yourself.</span>
          </p>
          <div className="panel stack-16">
            {FIELDS.map((f) => (
              <label key={f.key} className="field">
                <span className="label">{f.label}</span>
                <input
                  className="input"
                  inputMode={f.integer ? "numeric" : "decimal"}
                  value={values[f.key]}
                  onChange={(e) => setValues({ ...values, [f.key]: e.target.value })}
                  aria-invalid={!!errors[f.key]}
                  aria-describedby={`${f.key}-hint`}
                />
                {errors[f.key] ? (
                  <span id={`${f.key}-hint`} className="status status-error field-error">
                    <BlockIcon size={14} />
                    {errors[f.key]}
                  </span>
                ) : (
                  <span id={`${f.key}-hint`} className="caption" style={{ display: "block", marginTop: 4 }}>
                    {f.hint}
                  </span>
                )}
              </label>
            ))}
            {chainPayouts && (
              <label className="field">
                <span className="label">Wallet address (optional)</span>
                <input className="input mono" value={wallet} onChange={(e) => setWallet(e.target.value)} aria-invalid={!!walletError} autoCapitalize="off" autoComplete="off" spellCheck={false} />
                {walletError ? (
                  <span className="status status-error field-error">
                    <BlockIcon size={14} />
                    {walletError}
                  </span>
                ) : (
                  <span className="caption" style={{ display: "block", marginTop: 4 }}>
                    Only if you want to be paid on chain. It is locked once your payment is approved, so check it carefully.
                  </span>
                )}
              </label>
            )}
          </div>
          {apiError && (
            <p className="status status-error" role="alert">
              <BlockIcon size={14} />
              {apiError}
            </p>
          )}
          <button className="btn btn-primary btn-block" onClick={confirm} disabled={busy} aria-busy={busy}>
            {busy && <span className="spinner" aria-hidden />}
            {busy ? "Deciding" : "Confirm details"}
          </button>
          <div style={{ textAlign: "center" }}>
            <button className="text-action" onClick={() => setStep("describe")}>
              Back
            </button>
          </div>
        </section>
      )}

      {step === "result" && outcome && (
        <section className="stack-16 fade-in">
          {outcome.outcome === "approved" ? (
            <>
              <div className="hero" style={{ paddingBottom: 8 }}>
                <p className="caption">You are eligible for</p>
                <p className="hero-amount" style={{ fontSize: 40, lineHeight: "50px", letterSpacing: -1.6 }}>
                  {splitUsd(outcome.amount).whole}
                  <span className="fraction" style={{ fontSize: 28 }}>
                    {splitUsd(outcome.amount).fraction}
                  </span>
                </p>
              </div>
              <div className="panel stack-8">
                <p className="status status-ok">
                  {outcome.needs_human ? <ClockIcon /> : <CheckIcon />}
                  {outcome.needs_human ? "Eligible, waiting for staff review" : "Eligible"}
                </p>
                <p className="small">{outcome.reason_text}</p>
                {outcome.log_index !== null && (
                  <Link href={`/explorer/${outcome.log_index}`} className="text-action">
                    See the signed decision on the public log
                  </Link>
                )}
              </div>
            </>
          ) : (
            <div className="panel stack-8" style={{ marginTop: 16 }}>
              <h1 className="page-heading">Not eligible under this rule</h1>
              <p className="status status-error">
                <BlockIcon />
                {outcome.reason_code.replace(/_/g, " ")}
              </p>
              <p className="small">{outcome.reason_text}</p>
              {outcome.log_index !== null && (
                <Link href={`/explorer/${outcome.log_index}`} className="text-action">
                  See the signed decision on the public log
                </Link>
              )}
              {appealed ? (
                <p className="status status-ok">
                  <CheckIcon />
                  Appeal opened. A named staff member will review it.
                </p>
              ) : (
                <button className="btn btn-secondary btn-block" onClick={appeal} disabled={busy}>
                  Ask a person to review this
                </button>
              )}
              {apiError && <p className="status status-error">{apiError}</p>}
            </div>
          )}

          {session && confirmed && (
            <div className="panel stack-8">
              <p className="label">Checked in this browser</p>
              <DecisionAudit
                caseId={session.id}
                facts={confirmed as unknown as Record<string, number>}
                decision={outcome}
                ruleRef={rule ? `${rule.rule_id}@${rule.version}` : undefined}
              />
            </div>
          )}

          {rule && (
            <div className="panel stack-8">
              <p className="label">Decided by</p>
              <p className="small">
                {rule.rule_id} v{rule.version}, published and signed by {rule.approved_by || "the programme lead"}.
              </p>
              <pre className="code">{`eligible: ${rule.rule.eligible}\namount:   ${rule.rule.amount}`}</pre>
              <RuleAudit rule={rule} />
            </div>
          )}

          <p className="notice">
            <InfoIcon />
            <span>
              This decision came from the rules service and is recorded on the public log without your name or phone.
              {program ? ` Amounts over ${formatUsd(program.human_review_above_usd)} are checked by a staff member before payment.` : ""}
            </span>
          </p>

          {session && (
            <div className="panel stack-8">
              <p className="label">Keep these to check or appeal your case</p>
              <p className="caption">Case code</p>
              <p className="mono">{session.id}</p>
              <p className="caption">Access code (private)</p>
              <p className="mono">{session.token}</p>
              <Link href="/appeal" className="text-action">Appeal a decision</Link>
            </div>
          )}

          <button className="btn btn-secondary btn-block" onClick={() => setStep("confirm")}>
            Change my details
          </button>
          <div style={{ textAlign: "center" }}>
            <Link href="/" className="text-action">
              Done
            </Link>
          </div>
        </section>
      )}
    </main>
  );
}
