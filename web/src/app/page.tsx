import Link from "next/link";
import { HeroAmount } from "@/components/amount";
import { RecordRow } from "@/components/record-row";
import { LOG, TREASURY } from "@/lib/demo-data";
import { formatUsd } from "@/lib/format";

const PRINCIPLES = [
  {
    title: "A signed rule decides",
    text: "AI only reads the application. A published rule, signed by a named person, makes the decision.",
  },
  {
    title: "Agents stay inside signed limits",
    text: "Every payment must match a signed approval and stay under its caps, or the gateway refuses it.",
  },
  {
    title: "Every step has a receipt",
    text: "Decisions, payouts and blocked attacks go on a public log anchored on ME Network.",
  },
];

export default function Home() {
  const recent = [...LOG].reverse().slice(0, 4);
  return (
    <main className="col stack-24">
      <section>
        <HeroAmount value={TREASURY.donated} label="Donated to Emergency rent support" />
        <p className="caption num" style={{ marginTop: -12, marginBottom: 20 }}>
          {formatUsd(TREASURY.paidOut)} paid out so far. Sample data.
        </p>
        <div className="actions">
          <Link href="/donate" className="btn btn-primary btn-compact">
            Donate
          </Link>
          <Link href="/apply" className="btn btn-secondary btn-compact">
            Apply
          </Link>
        </div>
        <p style={{ marginTop: 8 }}>
          <Link href="/track/demo" className="text-action">
            Track a donation
          </Link>
        </p>
      </section>

      <section className="stack-12" aria-labelledby="how">
        <h2 id="how" className="section-heading">
          How it works
        </h2>
        <ul className="stack-12">
          {PRINCIPLES.map((p) => (
            <li key={p.title} className="panel">
              <p className="row-title">{p.title}</p>
              <p className="small" style={{ marginTop: 4 }}>
                {p.text}
              </p>
            </li>
          ))}
        </ul>
      </section>

      <section className="panel" aria-labelledby="recent">
        <div className="panel-head">
          <h2 id="recent" className="section-heading">
            Recent records
          </h2>
          <Link href="/explorer" className="text-action">
            View all
          </Link>
        </div>
        <ul className="rows">
          {recent.map((e) => (
            <RecordRow key={e.index} entry={e} />
          ))}
        </ul>
      </section>
    </main>
  );
}
