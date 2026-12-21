"use client";

// Find help: every programme open now, and a check of which ones are likely to fit, worked out in this
// browser from each programme's published rule. Answers are not sent anywhere until the person
// chooses to apply. Discovery only goes one way: people find programmes, nobody can browse people.
import { programDetail, programLabel } from "@/lib/program-label";
import Link from "next/link";
import { useEffect, useMemo, useState } from "react";
import { getPrograms, getRules, type Program, type PublishedRule } from "@/lib/api";
import { previewRule, type Preview } from "@/lib/cel-lite";
import { programFields, readAnswer, ruleFor, savePrefill, type FactField } from "@/lib/fact-fields";
import { formatUsd } from "@/lib/format";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";

type Row = { program: Program; rule: PublishedRule | null; fields: FactField[] };

export default function FindHelpPage() {
  const [programs, setPrograms] = useState<Program[] | null | undefined>(undefined);
  const [rules, setRules] = useState<PublishedRule[] | null>(null);
  const [answers, setAnswers] = useState<Record<string, string>>({});

  useEffect(() => {
    getPrograms().then(setPrograms);
    getRules().then(setRules);
  }, []);

  const rows: Row[] = useMemo(
    () =>
      (programs ?? []).map((program) => {
        const rule = ruleFor(program, rules);
        return { program, rule, fields: programFields(program, rule) };
      }),
    [programs, rules],
  );

  // One question per fact, shared by every programme that asks it.
  const fields = useMemo(() => {
    const seen = new Map<string, FactField>();
    for (const r of rows) for (const f of r.fields) if (!seen.has(f.key)) seen.set(f.key, f);
    return [...seen.values()];
  }, [rows]);

  const checked = useMemo(() => {
    const errors: Record<string, string> = {};
    const values: Record<string, number> = {};
    for (const f of fields) {
      const a = readAnswer(f, answers[f.key] ?? "");
      if (a.error) errors[f.key] = a.error;
      else if (a.value !== undefined) values[f.key] = a.value;
    }
    const started = Object.keys(values).length > 0;
    const results = new Map<string, Preview>();
    if (started) {
      for (const r of rows) {
        if (!r.rule) {
          results.set(r.program.id, { status: "unknown", missing: [], why: "This programme's rule could not be loaded. Apply to find out." });
          continue;
        }
        const own = Object.fromEntries(Object.entries(values).filter(([k]) => r.fields.some((f) => f.key === k)));
        results.set(r.program.id, previewRule(r.rule.rule, own));
      }
    }
    return { errors, results, started };
  }, [answers, fields, rows]);

  const likely = [...checked.results.values()].filter((p) => p.status === "eligible").length;
  const labelOf = (key: string) => fields.find((f) => f.key === key)?.label.toLowerCase() ?? key;

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Find help</h1>
        <p className="support">
          See every programme that is open now, and check which ones are likely to fit you. Each one decides by a published rule,
          so you can see the answer before you apply.
        </p>
      </div>

      <p className="notice">
        <InfoIcon />
        <span>
          Your answers stay in this browser. Nothing is sent or saved until you choose to apply, and nobody can look you up here.
        </span>
      </p>

      {programs === undefined && <p className="small">Loading programmes</p>}
      {programs === null && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          Could not reach the Glassbox service. Please try again in a moment.
        </p>
      )}
      {programs?.length === 0 && (
        <div className="panel stack-8">
          <p className="row-title">No programme is open right now</p>
          <p className="small">Programmes open when a charity publishes a rule. Please check back.</p>
        </div>
      )}

      {rows.length > 0 && (
        <>
          {fields.length > 0 && (
            <section className="panel stack-16" aria-labelledby="situation">
              <div className="panel-head">
                <h2 id="situation" className="section-heading">
                  Your situation
                </h2>
                {checked.started && (
                  <button type="button" className="text-action" onClick={() => setAnswers({})}>
                    Clear answers
                  </button>
                )}
              </div>
              <p className="small">Answer what you can. Each programme shows what else it needs.</p>
              <div className="grid-2">
                {fields.map((f) => (
                  <label key={f.key} className="field">
                    <span className="label">{f.label}</span>
                    <input
                      className="input"
                      inputMode={f.integer ? "numeric" : "decimal"}
                      value={answers[f.key] ?? ""}
                      onChange={(e) => setAnswers({ ...answers, [f.key]: e.target.value })}
                      aria-invalid={!!checked.errors[f.key]}
                      aria-describedby={`${f.key}-hint`}
                    />
                    {checked.errors[f.key] ? (
                      <span id={`${f.key}-hint`} className="status status-error field-error">
                        <BlockIcon size={14} />
                        {checked.errors[f.key]}
                      </span>
                    ) : (
                      <span id={`${f.key}-hint`} className="caption" style={{ display: "block", marginTop: 4 }}>
                        {f.hint}
                      </span>
                    )}
                  </label>
                ))}
              </div>
            </section>
          )}

          <section className="stack-12" aria-labelledby="open" aria-live="polite">
            <div className="panel-head" style={{ marginBottom: 0 }}>
              <h2 id="open" className="section-heading">
                Open programmes
              </h2>
              <span className="caption num">
                {checked.started ? `${likely} of ${rows.length} likely to fit` : `${rows.length} open`}
              </span>
            </div>

            {rows.map(({ program, rule }) => {
              const p = checked.results.get(program.id);
              return (
                <article key={program.id} className="panel stack-12">
                  <div className="stack-8">
                    <h3 className="row-title">{programLabel(program)}</h3>
                    {programDetail(program) !== "" && (
                      <details>
                        <summary className="caption text-action">About this programme</summary>
                        <p className="small" style={{ marginTop: 8 }}>{programDetail(program)}</p>
                      </details>
                    )}
                    <p className="caption">
                      Decided by {rule ? `${rule.rule_id} v${rule.version}, signed by ${rule.approved_by || "the programme lead"}` : program.rule}.
                      {" "}A staff member checks awards over {formatUsd(program.human_review_above_usd)}.
                    </p>
                  </div>

                  {p?.status === "eligible" && (
                    <div className="stack-8 fade-in">
                      <p className="status status-ok">
                        <CheckIcon />
                        Likely eligible for {formatUsd(p.amount)}
                      </p>
                      {p.needsHuman && <p className="small">This amount would be checked by a named staff member before payment.</p>}
                    </div>
                  )}
                  {p?.status === "not_eligible" && (
                    <div className="stack-8 fade-in">
                      <p className="status status-quiet">
                        <BlockIcon />
                        Probably not eligible
                      </p>
                      <p className="small">{p.reason} If an answer is wrong, change it above. You can still apply and ask a person to review.</p>
                    </div>
                  )}
                  {p?.status === "unknown" && (
                    <p className="status status-quiet fade-in">
                      <InfoIcon />
                      {p.missing.length ? `Answer ${p.missing.map(labelOf).join(", ")} to check this one.` : p.why}
                    </p>
                  )}

                  <div>
                    <Link
                      href={`/apply?program=${encodeURIComponent(program.id)}`}
                      className={`btn btn-compact ${p?.status === "eligible" ? "btn-primary" : "btn-secondary"}`}
                      onClick={() => savePrefill(answers)}
                    >
                      {checked.started ? "Apply with these answers" : "Apply"}
                    </Link>
                  </div>
                </article>
              );
            })}
          </section>

          <p className="caption">
            This is a preview worked out from each published rule. Your official decision comes from the rules service when you apply,
            and is recorded on the public log without your name or phone number.
          </p>
        </>
      )}
    </main>
  );
}
