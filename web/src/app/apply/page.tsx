"use client";

// Recipient flow: describe situation -> confirm facts -> see what the published rule says.
// When the message reader is on, step 2 starts pre-filled from what was written; otherwise facts are entered directly.
// Details go to the API, the applicant confirms them, and the published rule decides.
import { useEffect, useState } from "react";
import Link from "next/link";
import { getCharity, getPrograms, getRules, send, suggestFacts, type Decision, type Program, type PublishedRule } from "@/lib/api";
import { formatUsd, splitUsd } from "@/lib/format";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";
import { DecisionAudit } from "@/components/decision-audit";
import { NotificationSettings } from "@/components/notification-settings";
import { EvidenceUpload } from "@/components/evidence-upload";
import { ApplicantNotifySettings } from "@/components/notify-settings";
import { RuleAudit } from "@/components/rule-audit";
import { MeIdStatusLine, WalletHelp } from "./me-wallet";
import { programDetail, programLabel } from "@/lib/program-label";
import { applySuggestions, clearPrefill, loadPrefill, programFields, readAnswer, readerFits, ruleFor, type FactField } from "@/lib/fact-fields";

type Step = "describe" | "confirm" | "result";

// Used only when the API is older and sends no fact schema with the programme.
const RENT_FIELDS: FactField[] = [
  { key: "monthly_income_usd", label: "Monthly household income (USD)", hint: "All income, before rent", integer: false, min: 0, required: true },
  { key: "arrears_months", label: "Months behind on rent", hint: "Whole months", integer: true, min: 0, required: true },
  { key: "arrears_usd", label: "Rent owed (USD)", hint: "Total you are behind", integer: false, min: 0, required: true },
  { key: "household_size", label: "People in your household", hint: "Including you", integer: true, min: 1, required: true },
];

export default function ApplyPage() {
  const [step, setStep] = useState<Step>("describe");
  const [story, setStory] = useState("");
  const [values, setValues] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [programs, setPrograms] = useState<Program[] | null | undefined>(undefined);
  const [rules, setRules] = useState<PublishedRule[] | null>(null);
  const [prefilled, setPrefilled] = useState(false);
  const [outcome, setOutcome] = useState<Decision | null>(null);
  const [program, setProgram] = useState<Program | null>(null);
  const [rule, setRule] = useState<PublishedRule | null>(null);
  const [busy, setBusy] = useState(false);
  const [apiError, setApiError] = useState("");
  const [session, setSession] = useState<{ id: string; token: string } | null>(null);
  const [confirmed, setConfirmed] = useState<Record<string, number> | null>(null);
  // Only asked for when this deployment pays on chain; an address is optional even then.
  const [chainPayouts, setChainPayouts] = useState(false);
  const [wallet, setWallet] = useState("");
  const [walletError, setWalletError] = useState("");
  const [appealed, setAppealed] = useState(false);
  // Optional ways to reach the applicant. Each one given is switched on; they can change that afterwards.
  const [phone, setPhone] = useState("");
  const [email, setEmail] = useState("");
  const [contactErrors, setContactErrors] = useState<{ phone?: string; email?: string }>({});
  // The message reader: on when this deployment has one; what it found is only ever a suggestion the applicant checks.
  const [intake, setIntake] = useState(false);
  const [reading, setReading] = useState(false);
  const [suggested, setSuggested] = useState<string[]>([]);
  // "ok" = it read the message (it may have found nothing), "failed" = it could not this time, "" = not asked.
  const [readState, setReadState] = useState<"" | "ok" | "failed">("");
  // The last text sent, with its answer, so Back then Continue with the same words does not ask again.
  const [lastRead, setLastRead] = useState<{ text: string; facts: Record<string, number> | null } | null>(null);

  useEffect(() => {
    // ?program=<id> opens that programme (Find help links here); with one programme open, it is that one.
    const wanted = new URLSearchParams(window.location.search).get("program");
    getPrograms().then((ps) => {
      setPrograms(ps);
      const pick = ps?.find((p) => p.id === wanted) ?? (ps?.length === 1 ? ps[0] : null);
      setProgram(pick ?? null);
    });
    getRules().then(setRules);
    getCharity().then((c) => {
      setChainPayouts(c?.chain_payouts === true);
      setIntake(c?.intake === true);
    });
    const carried = loadPrefill();
    if (Object.keys(carried).length) {
      setValues(carried);
      setPrefilled(true);
    }
  }, []);

  useEffect(() => setRule(program ? ruleFor(program, rules) : null), [program, rules]);
  const fields: FactField[] = program ? (programFields(program, rule).length ? programFields(program, rule) : RENT_FIELDS) : [];

  async function continueToConfirm() {
    const next: { phone?: string; email?: string } = {};
    const p = phone.trim();
    const e = email.trim();
    if (p !== "" && !/^\+[1-9][0-9]{6,14}$/.test(p)) next.phone = "Use the international form, like +254700000000.";
    if (e !== "" && (e.length > 254 || !/^[^\s@,;<>]+@[^\s@,;<>]+\.[^\s@,;<>]+$/.test(e))) next.email = "That does not look like an email address.";
    setContactErrors(next);
    if (Object.keys(next).length) return;
    const text = story.trim();
    if (!intake || text === "" || !readerFits(fields)) {
      setReadState("");
      setSuggested([]);
      return setStep("confirm");
    }
    let facts: Record<string, number> | null;
    if (lastRead && lastRead.text === text) {
      facts = lastRead.facts;
    } else {
      setReading(true);
      try {
        // A slow reader must never hold the applicant up: after ten seconds they go on and fill the numbers in themselves.
        const found = await Promise.race([
          suggestFacts(text),
          new Promise<never>((_, reject) => setTimeout(() => reject(new Error("timeout")), 10_000)),
        ]);
        facts = found.facts ?? {};
      } catch {
        facts = null;
      }
      setLastRead({ text, facts });
      setReading(false);
    }
    if (facts === null) {
      setReadState("failed");
      setSuggested([]);
    } else {
      // What the applicant typed or edited, and anything from Find help, is kept. A number from an earlier reading that they did not touch is read again if the words changed.
      const applied = applySuggestions(values, facts, fields, lastRead && lastRead.text !== text ? { facts: lastRead.facts, keys: suggested } : undefined);
      setValues(applied.values);
      setSuggested(applied.suggested);
      setReadState("ok");
    }
    setStep("confirm");
  }

  // Fields the reader left empty, named for the note on step 2 (a typed or Find help value counts as found).
  const notFound = fields.filter((f) => !suggested.includes(f.key) && (values[f.key] ?? "").trim() === "");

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
    const next: Record<string, string> = {};
    const facts: Record<string, number> = {};
    for (const f of fields) {
      const a = readAnswer(f, values[f.key] ?? "");
      if (a.error) next[f.key] = a.error;
      else if (a.value === undefined) {
        if (f.required) next[f.key] = "Enter a number";
      } else facts[f.key] = a.value;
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
      const app = await send<{ id: string; access_token: string }>("/v1/applications", {
        program: program.id,
        channel: "web",
        facts,
        ...(address ? { payout_address: address } : {}),
        ...(phone.trim() ? { phone: phone.trim() } : {}),
        ...(email.trim() ? { email: email.trim() } : {}),
      });
      const auth = { "X-Access-Token": app.access_token };
      await send(`/v1/applications/${app.id}/confirm`, { facts }, auth);
      setOutcome(await send<Decision>(`/v1/evaluate/${app.id}`, {}, auth));
      setSession({ id: app.id, token: app.access_token });
      setConfirmed(facts);
      clearPrefill();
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
            <h1 className="page-heading">{program ? programLabel(program) : "Apply for support"}</h1>
            {program && programDetail(program) !== "" && (
              <details>
                <summary className="text-action">About this programme</summary>
                <p className="small" style={{ marginTop: 8 }}>{programDetail(program)}</p>
              </details>
            )}
            <p className="support">Tell us what is happening. You will check every detail before anything is decided.</p>
          </div>
          {programs && programs.length > 1 && (
            <div className="panel stack-12">
              <p className="label">Programme</p>
              <div className="segments" role="group" aria-label="Choose a programme">
                {programs.map((p) => (
                  <button key={p.id} type="button" className="segment" aria-pressed={program?.id === p.id} onClick={() => setProgram(p)}>
                    {programLabel(p)}
                  </button>
                ))}
              </div>
              <Link href="/find-help" className="text-action">Not sure which one fits? Find help</Link>
            </div>
          )}
          {programs?.length === 0 && (
            <p className="status status-quiet">
              <InfoIcon size={14} />
              No programme is accepting applications right now.
            </p>
          )}
          {programs === null && (
            <p className="status status-error" role="alert">
              <BlockIcon size={14} />
              Could not reach the Glassbox service. Please try again in a moment.
            </p>
          )}
          <label className="field">
            <span className="label">Your situation</span>
            <textarea
              className="textarea"
              value={story}
              onChange={(e) => setStory(e.target.value)}
              placeholder="For example: I am two months behind on rent after losing shifts at work."
            />
          </label>
          <div className="panel stack-12">
            <p className="label">How can we reach you? (optional)</p>
            <label className="field">
              <span className="label">Phone number</span>
              <input
                className="input"
                type="tel"
                inputMode="tel"
                autoComplete="tel"
                value={phone}
                onChange={(e) => setPhone(e.target.value)}
                aria-invalid={!!contactErrors.phone}
                placeholder="+254700000000"
              />
              {contactErrors.phone && (
                <span className="status status-error field-error">
                  <BlockIcon size={14} />
                  {contactErrors.phone}
                </span>
              )}
            </label>
            <label className="field">
              <span className="label">Email address</span>
              <input
                className="input"
                type="email"
                inputMode="email"
                autoComplete="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                aria-invalid={!!contactErrors.email}
                placeholder="you@example.org"
              />
              {contactErrors.email && (
                <span className="status status-error field-error">
                  <BlockIcon size={14} />
                  {contactErrors.email}
                </span>
              )}
            </label>
            <p className="caption">
              We use these only to message you about this application, by text, by email or both, as you choose. You can change that at any time under{" "}
              <Link href="/settings" className="text-action">Contact settings</Link>.
            </p>
          </div>
          <button className="btn btn-primary btn-block" onClick={continueToConfirm} disabled={!program || reading} aria-busy={reading}>
            {reading && <span className="spinner" aria-hidden />}
            {reading ? "Reading your message" : "Continue"}
          </button>
          <p className="caption" role="status" aria-live="polite">
            {reading ? "Reading your message to fill in the numbers. This can take a few seconds." : ""}
          </p>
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
          <p className="notice" role="status" aria-live="polite">
            <InfoIcon />
            <span>
              {prefilled
                ? "We filled in the answers you gave on Find help. Check each one before you confirm."
                : readState === "failed"
                  ? "We could not read your message this time. Please fill the numbers in yourself."
                  : readState === "ok" && suggested.length > 0
                    ? "We read these from your message. Check every number and correct anything that is wrong: nothing is decided until you confirm."
                    : readState === "ok"
                      ? "We could not find any numbers in your message. Please fill these in yourself."
                      : "Please fill these in yourself."}
              {readState === "ok" && suggested.length > 0 && notFound.length > 0 && (
                <>
                  <br />
                  We could not find: {notFound.map((f) => f.label).join(", ")}.
                </>
              )}
            </span>
          </p>
          <div className="panel stack-16">
            {fields.map((f) => (
              <label key={f.key} className="field">
                <span className="label">
                  {f.label}
                  {suggested.includes(f.key) && <span className="caption"> (From your message)</span>}
                </span>
                <input
                  className="input"
                  inputMode={f.integer ? "numeric" : "decimal"}
                  value={values[f.key] ?? ""}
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
                <MeIdStatusLine address={wallet} />
                <WalletHelp onUse={setWallet} />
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
                facts={confirmed}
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

          {session && (
            <div className="panel stack-8">
              <p className="label">Contact settings</p>
              <NotificationSettings caseId={session.id} token={session.token} />
              <ApplicantNotifySettings caseId={session.id} token={session.token} />
            </div>
          )}

          {session && (
            <div className="panel stack-8">
              <EvidenceUpload caseId={session.id} token={session.token} />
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
