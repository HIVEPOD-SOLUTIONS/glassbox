"use client";

// Recipient flow: describe situation -> confirm facts -> see what the published rule says.
// The intake agent is not connected yet, so facts are entered directly in step 2.
import { useState } from "react";
import Link from "next/link";
import { evaluateRent, RULE, type Outcome, type RentFacts } from "@/lib/rules";
import { formatUsd, splitUsd } from "@/lib/format";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";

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
  const [outcome, setOutcome] = useState<Outcome | null>(null);

  function confirm() {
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
    if (Object.keys(next).length) return;
    setOutcome(evaluateRent(facts));
    setStep("result");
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
          </div>
          <button className="btn btn-primary btn-block" onClick={confirm}>
            Confirm details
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
                  {outcome.needsHuman ? <ClockIcon /> : <CheckIcon />}
                  {outcome.needsHuman ? "Eligible, waiting for staff review" : "Eligible"}
                </p>
                <p className="small">{outcome.reason}</p>
              </div>
            </>
          ) : (
            <div className="panel stack-8" style={{ marginTop: 16 }}>
              <h1 className="page-heading">Not eligible under this rule</h1>
              <p className="status status-error">
                <BlockIcon />
                {outcome.reasonCode === "income_too_high" ? "Income above the limit" : "No arrears reported"}
              </p>
              <p className="small">{outcome.reason}</p>
              <p className="small">If a fact is wrong, go back and correct it. You can also ask a person to review this.</p>
            </div>
          )}

          <div className="panel stack-8">
            <p className="label">Decided by</p>
            <p className="small">
              {RULE.rule_id} v{RULE.version}, published and signed by the programme lead.
            </p>
            <pre className="code">{`eligible: ${RULE.eligible}\namount:   ${RULE.amount}`}</pre>
          </div>

          <p className="notice">
            <InfoIcon />
            <span>
              This is a preview worked out in your browser. Your official decision comes from the rules service and
              is recorded on the public log. Maximum award is {formatUsd(250)}.
            </span>
          </p>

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
