"use client";

// Guided rule builder with a simulator: write the settings, see the generated rule and the
// source hash, and test it against anonymised past applications before publishing.
// Signing and publishing need the API and a signing key, so this produces a draft only.
import { useEffect, useMemo, useState } from "react";
import Link from "next/link";
import { RULE_VERSIONS, SAMPLE_APPLICATIONS } from "@/lib/demo-data";
import { formatUsd } from "@/lib/format";
import { InfoIcon } from "@/components/icons";

type Settings = { incomeLimit: string; minArrears: string; maxAward: string; reviewAbove: string };

const FIELDS: { key: keyof Settings; label: string; hint: string }[] = [
  { key: "incomeLimit", label: "Income limit per month (USD)", hint: "Households must earn less than this" },
  { key: "minArrears", label: "Minimum months behind", hint: "Whole months" },
  { key: "maxAward", label: "Maximum award (USD)", hint: "Awards never exceed this" },
  { key: "reviewAbove", label: "Staff review above (USD)", hint: "A named person checks larger awards" },
];

const cur = RULE_VERSIONS[0];

function run(s: { incomeLimit: number; minArrears: number; maxAward: number }, a: (typeof SAMPLE_APPLICATIONS)[number]) {
  if (!(a.income < s.incomeLimit && a.months >= s.minArrears)) return 0;
  return Math.min(a.owed, s.maxAward);
}

export default function RuleBuilderPage() {
  const [v, setV] = useState<Settings>({
    incomeLimit: String(cur.incomeLimit),
    minArrears: String(cur.minArrears),
    maxAward: String(cur.maxAward),
    reviewAbove: String(cur.reviewAbove),
  });
  const [hash, setHash] = useState("");

  const nums = {
    incomeLimit: Number(v.incomeLimit),
    minArrears: Number(v.minArrears),
    maxAward: Number(v.maxAward),
    reviewAbove: Number(v.reviewAbove),
  };
  const valid = Object.values(nums).every((n) => Number.isFinite(n) && n >= 0) && v.incomeLimit !== "" && v.maxAward !== "";

  const source = useMemo(
    () =>
      valid
        ? `eligible: facts.monthly_income_usd < ${nums.incomeLimit.toFixed(1)} && facts.arrears_months >= ${nums.minArrears}\namount:   facts.arrears_usd < ${nums.maxAward.toFixed(1)} ? facts.arrears_usd : ${nums.maxAward.toFixed(1)}`
        : "",
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [v, valid],
  );

  useEffect(() => {
    if (!source) return setHash("");
    crypto.subtle.digest("SHA-256", new TextEncoder().encode(source)).then((d) =>
      setHash("sha256:" + Array.from(new Uint8Array(d), (b) => b.toString(16).padStart(2, "0")).join("")),
    );
  }, [source]);

  const sim = useMemo(() => {
    if (!valid) return null;
    let approvedNew = 0, approvedOld = 0, costNew = 0, costOld = 0, gain = 0, lose = 0, review = 0;
    for (const a of SAMPLE_APPLICATIONS) {
      const n = run(nums, a);
      const o = run(cur, a);
      if (n > 0) { approvedNew++; costNew += n; if (n > nums.reviewAbove) review++; }
      if (o > 0) { approvedOld++; costOld += o; }
      if (n > 0 && o === 0) gain++;
      if (n === 0 && o > 0) lose++;
    }
    return { approvedNew, approvedOld, costNew, costOld, gain, lose, review };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [v, valid]);

  function download() {
    const draft = { rule_id: "emergency-rent", version: cur.version + 1, source, source_hash: hash, ...nums, status: "draft" };
    const url = URL.createObjectURL(new Blob([JSON.stringify(draft, null, 2)], { type: "application/json" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `emergency-rent-v${cur.version + 1}-draft.json`;
    a.click();
    URL.revokeObjectURL(url);
  }

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <Link href="/charity" className="text-action">
        Back to dashboard
      </Link>
      <div className="stack-8">
        <h1 className="page-heading">New rule version</h1>
        <p className="support">Change the settings, then test against {SAMPLE_APPLICATIONS.length} anonymised past applications.</p>
      </div>

      <div className="grid-2">
        <section className="panel stack-16" aria-labelledby="settings">
          <h2 id="settings" className="section-heading">
            Settings
          </h2>
          {FIELDS.map((f) => (
            <label key={f.key} className="field">
              <span className="label">{f.label}</span>
              <input
                className="input"
                inputMode="decimal"
                value={v[f.key]}
                onChange={(e) => setV({ ...v, [f.key]: e.target.value })}
                aria-invalid={v[f.key] !== "" && !Number.isFinite(Number(v[f.key]))}
              />
              <span className="caption" style={{ display: "block", marginTop: 4 }}>
                {f.hint}
              </span>
            </label>
          ))}
        </section>

        <div className="stack-24">
          <section className="panel stack-12" aria-labelledby="sim" aria-live="polite">
            <h2 id="sim" className="section-heading">
              Simulator
            </h2>
            {sim ? (
              <>
                <div className="table-wrap">
                  <table className="table">
                    <thead>
                      <tr>
                        <th />
                        <th>Current v{cur.version}</th>
                        <th>This draft</th>
                      </tr>
                    </thead>
                    <tbody>
                      <tr>
                        <td>Approved</td>
                        <td>{sim.approvedOld}</td>
                        <td>{sim.approvedNew}</td>
                      </tr>
                      <tr>
                        <td>Total cost</td>
                        <td>{formatUsd(sim.costOld)}</td>
                        <td>{formatUsd(sim.costNew)}</td>
                      </tr>
                    </tbody>
                  </table>
                </div>
                <p className="small">
                  {sim.gain} newly eligible, {sim.lose} no longer eligible, {sim.review} would wait for staff review.
                </p>
              </>
            ) : (
              <p className="small">Enter a number in every field to run the simulation.</p>
            )}
          </section>

          <section className="panel stack-12" aria-labelledby="gen">
            <h2 id="gen" className="section-heading">
              Generated rule
            </h2>
            <pre className="code">{source || "Waiting for valid settings"}</pre>
            <p className="caption">Source hash</p>
            <p className="mono">{hash || "n/a"}</p>
          </section>
        </div>
      </div>

      <button className="btn btn-primary btn-block" onClick={download} disabled={!valid} style={{ maxWidth: 360 }}>
        Download draft
      </button>
      <p className="notice">
        <InfoIcon />
        <span>
          Signing and publishing need a programme lead&apos;s key and the rules service. Until they are connected, this
          saves a draft file and nothing is logged. A published rule applies only from its effective date.
        </span>
      </p>
    </main>
  );
}
