"use client";

// Guided rule builder with a simulator: write the settings, see the generated rule and the
// source hash, test it, save it as a draft, then sign and publish it with your own key.
import { useEffect, useMemo, useState } from "react";
import Link from "next/link";
import { StaffGate } from "@/components/staff-gate";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { SAMPLE_APPLICATIONS } from "@/lib/demo-data";
import { API_BASE, get, getRules, type PublishedRule } from "@/lib/api";
import { staffCall, type StaffMember } from "@/lib/staff";
import { signRecord, signRecordWithPasskey, type SigningKey } from "@/lib/sign";
import { explainCeremonyError, passkeysSupported } from "@/lib/staff-passkeys";
import { formatUsd } from "@/lib/format";
import { exactDecimal, isExactAmount } from "@/lib/rule-literal";

type Settings = { incomeLimit: string; minArrears: string; maxAward: string; reviewAbove: string; effective: string };

const FIELDS: { key: Exclude<keyof Settings, "effective">; label: string; hint: string }[] = [
  { key: "incomeLimit", label: "Income limit per month (USD)", hint: "Households must earn less than this" },
  { key: "minArrears", label: "Minimum months behind", hint: "Whole months" },
  { key: "maxAward", label: "Maximum award (USD)", hint: "Awards never exceed this" },
  { key: "reviewAbove", label: "Staff review above (USD)", hint: "A named person checks larger awards" },
];

const tomorrow = () => new Date(Date.now() + 864e5).toISOString().slice(0, 10);

/** Read the current settings back out of a published rule's CEL, when it has the standard shape. */
function parseSettings(r: PublishedRule["rule"]): Partial<Settings> {
  const e = /< ([\d.]+) && .*>= (\d+)/.exec(r.eligible);
  const a = /< ([\d.]+) \?/.exec(r.amount);
  return {
    incomeLimit: e ? String(Number(e[1])) : undefined,
    minArrears: e ? e[2] : undefined,
    maxAward: a ? String(Number(a[1])) : undefined,
    reviewAbove: String(r.human_review_above_usd),
  };
}

/** A saved draft, as GET /v1/rules/drafts lists it. Anyone who can publish rules sees every draft, so a second person can publish it. */
type DraftRow = {
  id: string;
  version: number;
  source_hash: string;
  created_by: string;
  author: string;
  rule: { rule_id: string; version: number; amount: string; effective_from: string; max_award_usd?: number; human_review_above_usd?: number };
};

function buildRule(rule_id: string, version: number, n: Record<string, number>, effective: string, approver: string) {
  const inc = exactDecimal(n.incomeLimit);
  const max = exactDecimal(n.maxAward);
  return {
    rule_id,
    version,
    description: "Rent arrears support for low-income households",
    facts_schema: "specs/facts/rent-v1.json",
    eligible: `facts.monthly_income_usd < ${inc} && facts.arrears_months >= ${n.minArrears}`,
    amount: `facts.arrears_usd < ${max} ? facts.arrears_usd : ${max}`,
    reasons: {
      income_too_high: `!(facts.monthly_income_usd < ${inc})`,
      no_arrears: `!(facts.arrears_months >= ${n.minArrears})`,
    },
    reason_texts: {
      income_too_high: `Monthly income is ${formatUsd(n.incomeLimit)} or more, above this programme's limit.`,
      no_arrears: "No rent arrears were reported, and this programme covers arrears only.",
      eligible: `Eligible. Income is under ${formatUsd(n.incomeLimit)} a month with at least ${n.minArrears} month${n.minArrears === 1 ? "" : "s"} of arrears.`,
    },
    human_review_above_usd: n.reviewAbove,
    max_award_usd: n.maxAward, // the most this rule may award to one case, and the most an appeal may overturn a decision to
    approved_by: approver,
    effective_from: `${effective}T00:00:00Z`,
  };
}

export default function RuleBuilderPage() {
  return <StaffGate>{(staff, signOut) => <Builder staff={staff} signOut={signOut} />}</StaffGate>;
}

function run(s: { incomeLimit: number; minArrears: number; maxAward: number }, a: (typeof SAMPLE_APPLICATIONS)[number]) {
  if (!(a.income < s.incomeLimit && a.months >= s.minArrears)) return 0;
  return Math.min(a.owed, s.maxAward);
}

function Builder({ staff, signOut }: { staff: StaffMember; signOut: () => void }) {
  const [current, setCurrent] = useState<PublishedRule | null>(null);
  const [nextVersion, setNextVersion] = useState(1);
  const [v, setV] = useState<Settings>({ incomeLimit: "300", minArrears: "1", maxAward: "250", reviewAbove: "200", effective: tomorrow() });
  const [charity, setCharity] = useState("");
  const [draft, setDraft] = useState<{ id: string; source_hash: string } | null>(null);
  const [drafts, setDrafts] = useState<DraftRow[]>([]);
  const [picked, setPicked] = useState<DraftRow | null>(null);
  const [seed, setSeed] = useState("");
  const [keys, setKeys] = useState<SigningKey[]>([]);
  const [keyId, setKeyId] = useState("");
  const [useSeed, setUseSeed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [published, setPublished] = useState<number | null>(null);
  const allowed = staff.role === "program_lead" || staff.role === "admin";

  useEffect(() => {
    // The next version must clear everything that exists, drafts included: an unpublished draft
    // already holds its number, and the API refuses a second one with the same version.
    Promise.all([getRules(), staffCall<DraftRow[]>("/v1/rules/drafts").catch(() => [] as DraftRow[])]).then(([rs, drafts]) => {
      const cur = rs?.find((r) => r.in_effect) ?? rs?.find((r) => r.status === "published" && !r.scheduled) ?? null;
      setCurrent(cur);
      setDrafts(drafts);
      setNextVersion(Math.max(0, ...(rs ?? []).map((r) => r.version), ...drafts.map((d) => d.version)) + 1);
      if (cur) setV((s) => ({ ...s, ...Object.fromEntries(Object.entries(parseSettings(cur.rule)).filter(([, x]) => x !== undefined)) }));
    });
    get<{ root_did: string }>(API_BASE, "/v1/charity").then((c) => setCharity(c?.root_did ?? ""));
  }, []);

  const nums = { incomeLimit: Number(v.incomeLimit), minArrears: Number(v.minArrears), maxAward: Number(v.maxAward), reviewAbove: Number(v.reviewAbove) };
  const valid =
    Object.values(nums).every((n) => Number.isFinite(n) && n >= 0) &&
    isExactAmount(nums.incomeLimit) && isExactAmount(nums.maxAward) && isExactAmount(nums.reviewAbove) &&
    v.incomeLimit !== "" && v.maxAward !== "" && Number.isInteger(nums.minArrears) && /^\d{4}-\d{2}-\d{2}$/.test(v.effective);
  const rule = useMemo(
    () => (valid ? buildRule(current?.rule_id ?? "emergency-rent", nextVersion, nums, v.effective, staff.signing_did) : null),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [v, valid, current, nextVersion, staff.signing_did],
  );

  const curNums = current ? { incomeLimit: Number(parseSettings(current.rule).incomeLimit ?? 0), minArrears: Number(parseSettings(current.rule).minArrears ?? 0), maxAward: Number(parseSettings(current.rule).maxAward ?? 0) } : null;
  const sim = useMemo(() => {
    if (!valid || !curNums) return null;
    let approvedNew = 0, approvedOld = 0, costNew = 0, costOld = 0, gain = 0, lose = 0, review = 0;
    for (const a of SAMPLE_APPLICATIONS) {
      const n = run(nums, a);
      const o = run(curNums, a);
      if (n > 0) { approvedNew++; costNew += n; if (n > nums.reviewAbove) review++; }
      if (o > 0) { approvedOld++; costOld += o; }
      if (n > 0 && o === 0) gain++;
      if (n === 0 && o > 0) lose++;
    }
    return { approvedNew, approvedOld, costNew, costOld, gain, lose, review };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [v, valid, current]);

  async function saveDraft() {
    if (!rule) return;
    setBusy(true);
    setError("");
    try {
      setDraft(await staffCall<{ id: string; source_hash: string }>("/v1/rules", "POST", rule));
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy(false);
  }

  useEffect(() => {
    if (!passkeysSupported()) return;
    staffCall<{ keys: SigningKey[] }>("/v1/me/signing-keys").then(
      (r) => {
        setKeys(r.keys);
        setKeyId((id) => id || r.keys[0]?.credential_id || "");
      },
      () => setKeys([]),
    );
  }, []);
  const passkey = keys.length > 0 && !useSeed;

  // What gets published: a draft just saved here, or one that someone else saved and this person picked.
  const target = picked
    ? { id: picked.id, source_hash: picked.source_hash, rule: picked.rule }
    : draft && rule
      ? { id: draft.id, source_hash: draft.source_hash, rule }
      : null;

  async function publish() {
    if (!target) return;
    setBusy(true);
    setError("");
    try {
      const unsigned = {
        v: 1, type: "rule.publish", ts: new Date().toISOString().replace(/\.\d+Z$/, "Z"), charity, subject: `rule_${target.rule.rule_id}`,
        body: { rule_id: target.rule.rule_id, version: target.rule.version, source_hash: target.source_hash, amount_expr: target.rule.amount, effective_from: target.rule.effective_from },
      };
      const key = keys.find((k) => k.credential_id === keyId) ?? keys[0];
      const rec = passkey
        ? await signRecordWithPasskey<{ sig: string }>(unsigned as never, key)
        : await signRecord<{ sig: string }>({ ...unsigned, signer: staff.signing_did } as never, seed);
      const out = await staffCall<{ log_index: number }>(`/v1/rules/${target.id}/publish`, "POST", rec);
      setPublished(out.log_index);
      setSeed("");
    } catch (e) {
      setError(e instanceof DOMException ? explainCeremonyError(e, "sign in") : (e as Error).message);
    }
    setBusy(false);
  }

  if (!allowed)
    return (
      <main className="col stack-16" style={{ paddingTop: 16 }}>
        <Link href="/charity" className="text-action">Back to dashboard</Link>
        <p className="support">Only a programme lead or admin can draft and publish rules. You are signed in as {staff.display_name} ({staff.role.replace("_", " ")}).</p>
        <button className="text-action" onClick={signOut}>Sign out</button>
      </main>
    );

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <Link href="/charity" className="text-action">Back to dashboard</Link>
      <div className="stack-8">
        <h1 className="page-heading">New rule version {nextVersion}</h1>
        <p className="support">Change the settings, test them, save a draft, then sign and publish with your own key.</p>
      </div>

      <div className="grid-2">
        <section className="panel stack-16" aria-labelledby="settings">
          <h2 id="settings" className="section-heading">Settings</h2>
          {FIELDS.map((f) => (
            <label key={f.key} className="field">
              <span className="label">{f.label}</span>
              <input className="input" inputMode="decimal" value={v[f.key]} disabled={!!draft} onChange={(e) => setV({ ...v, [f.key]: e.target.value })} aria-invalid={v[f.key] !== "" && !Number.isFinite(Number(v[f.key]))} />
              <span className="caption" style={{ display: "block", marginTop: 4 }}>{f.hint}</span>
            </label>
          ))}
          <label className="field">
            <span className="label">Takes effect</span>
            <input className="input" type="date" value={v.effective} disabled={!!draft} onChange={(e) => setV({ ...v, effective: e.target.value })} />
            <span className="caption" style={{ display: "block", marginTop: 4 }}>Applies to decisions from this date, 00:00 UTC</span>
          </label>
        </section>

        <div className="stack-24">
          <section className="panel stack-12" aria-labelledby="sim" aria-live="polite">
            <h2 id="sim" className="section-heading">Simulator</h2>
            {sim ? (
              <>
                <div className="table-wrap">
                  <table className="table">
                    <thead><tr><th /><th>Current v{current?.version}</th><th>This draft</th></tr></thead>
                    <tbody>
                      <tr><td>Approved</td><td>{sim.approvedOld}</td><td>{sim.approvedNew}</td></tr>
                      <tr><td>Total cost</td><td>{formatUsd(sim.costOld)}</td><td>{formatUsd(sim.costNew)}</td></tr>
                    </tbody>
                  </table>
                </div>
                <p className="small">{sim.gain} newly eligible, {sim.lose} no longer eligible, {sim.review} would wait for staff review.</p>
                <p className="caption">Run on {SAMPLE_APPLICATIONS.length} built-in sample applications, not real cases.</p>
              </>
            ) : (
              <p className="small">Enter valid settings (and have a published rule to compare with) to run the simulation.</p>
            )}
          </section>

          <section className="panel stack-12" aria-labelledby="gen">
            <h2 id="gen" className="section-heading">Generated rule</h2>
            <pre className="code">{rule ? `eligible: ${rule.eligible}\namount:   ${rule.amount}\nreview above: $${rule.human_review_above_usd}\neffective: ${rule.effective_from}` : "Waiting for valid settings"}</pre>
            {draft && (<><p className="caption">Source hash</p><p className="mono">{draft.source_hash}</p></>)}
          </section>
        </div>
      </div>

      {published === null && drafts.length > 0 && (
        <section className="panel stack-12" aria-labelledby="waiting" style={{ maxWidth: 720 }}>
          <h2 id="waiting" className="section-heading">Drafts waiting to be published</h2>
          <p className="small">A rule is published by a different person than the one who drafted it. Review a colleague&apos;s draft here, then sign and publish it.</p>
          <ul className="stack-8">
            {drafts.map((d) => {
              const mine = d.created_by === staff.id;
              return (
                <li key={d.id} className="stack-4">
                  <strong>Version {d.version}</strong>, takes effect {d.rule.effective_from.slice(0, 10)}, up to {formatUsd(d.rule.max_award_usd ?? 0)} per case, staff review above {formatUsd(d.rule.human_review_above_usd ?? 0)}.
                  <span className="caption"> Drafted by {mine ? "you" : d.author || "another person"}. Source hash {d.source_hash.slice(0, 19)}…</span>
                  {mine ? (
                    <span className="caption">A different person has to publish this one.</span>
                  ) : (
                    <button className="btn btn-secondary btn-compact" type="button" onClick={() => setPicked(d)} disabled={picked?.id === d.id}>
                      {picked?.id === d.id ? "Selected below" : "Review and publish"}
                    </button>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      )}

      {error && (<p className="status status-error" role="alert"><BlockIcon size={14} />{error}</p>)}

      {published !== null ? (
        <div className="panel stack-8">
          <p className="status status-ok"><CheckIcon />Published and signed</p>
          <Link href={`/explorer/${published}`} className="text-action">See the signed record on the public log</Link>
        </div>
      ) : !target ? (
        <button className="btn btn-primary btn-block" onClick={saveDraft} disabled={!valid || busy} aria-busy={busy} style={{ maxWidth: 360 }}>
          {busy ? "Saving" : "Save draft"}
        </button>
      ) : (
        <section className="panel stack-12" style={{ maxWidth: 520 }}>
          <h2 className="section-heading">Sign and publish</h2>
          {passkey ? (
            <>
              <p className="small">{picked ? `Version ${picked.version}, drafted by ${picked.author || "another person"}.` : "Draft saved."} Publishing logs a record signed by you as {staff.display_name}, with your passkey. Your device will ask for your fingerprint, face or PIN, and the key never leaves it.</p>
              {keys.length > 1 && (
                <label className="field">
                  <span className="label">Passkey</span>
                  <select className="input" value={keyId} onChange={(e) => setKeyId(e.target.value)}>
                    {keys.map((k) => (<option key={k.credential_id} value={k.credential_id}>{k.name}</option>))}
                  </select>
                </label>
              )}
              <button className="btn btn-primary btn-block" onClick={publish} disabled={busy} aria-busy={busy}>
                {busy ? "Waiting for your passkey" : "Sign with passkey and publish"}
              </button>
              {staff.signing_did && (
                <button className="text-action" type="button" onClick={() => setUseSeed(true)}>Use my signing seed instead</button>
              )}
            </>
          ) : (
            <>
              <p className="small">
                {picked ? `Version ${picked.version}, drafted by ${picked.author || "another person"}.` : "Draft saved."} Publishing logs a record signed by you as {staff.display_name}.{" "}
                {staff.signing_did
                  ? "Paste your signing seed; it stays in this tab and is never sent."
                  : "You have no signing key yet. Add a passkey that can sign (an admin can send you a link), or have an admin record an Ed25519 key for you."}
              </p>
              {staff.signing_did && (
                <>
                  <label className="field">
                    <span className="label">Signing seed (base64)</span>
                    <input className="input mono" type="password" value={seed} onChange={(e) => setSeed(e.target.value)} autoComplete="off" />
                  </label>
                  <button className="btn btn-primary btn-block" onClick={publish} disabled={!seed || busy} aria-busy={busy}>
                    {busy ? "Publishing" : "Sign and publish"}
                  </button>
                  {keys.length > 0 && (
                    <button className="text-action" type="button" onClick={() => setUseSeed(false)}>Use my passkey instead</button>
                  )}
                </>
              )}
            </>
          )}
        </section>
      )}

      <p className="notice">
        <InfoIcon />
        <span>Your passkey signs the rule on your device, and anyone can check that signature on the public log. A published rule applies only from its effective date.</span>
      </p>
    </main>
  );
}
