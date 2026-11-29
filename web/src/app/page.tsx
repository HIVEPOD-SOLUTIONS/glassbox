import Link from "next/link";
import { HeroAmount } from "@/components/amount";
import { RecordRow } from "@/components/record-row";
import { getTreasury, recentEntries } from "@/lib/api";
import { formatUsd } from "@/lib/format";
import { LogAudit } from "@/components/log-audit";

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

export const dynamic = "force-dynamic";

export default async function Home() {
  const [treasury, log] = await Promise.all([getTreasury(), recentEntries(4)]);
  const recent = log?.entries ?? [];
  return (
    <main className="col stack-24">
      <section>
        <HeroAmount value={treasury?.donated ?? 0} label="Donated so far" />
        <p className="caption num" style={{ marginTop: -12, marginBottom: 20 }}>
          {treasury ? `${formatUsd(treasury.paid_out)} paid out so far.` : "The Glassbox service is not reachable right now."}
        </p>
        <div className="actions">
          <Link href="/donate" className="btn btn-primary btn-compact">
            Donate
          </Link>
          <Link href="/find-help" className="btn btn-secondary btn-compact">
            Find help
          </Link>
        </div>
        <p style={{ marginTop: 8, display: "flex", gap: 20, flexWrap: "wrap" }}>
          <Link href="/apply" className="text-action">
            Apply for support
          </Link>
          <Link href="/explorer" className="text-action">
            Browse the public ledger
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
        {recent.length === 0 ? (
          <p className="small">{log ? "No records yet." : "The log is not reachable right now."}</p>
        ) : (
          <ul className="rows">
            {recent.map((e) => (
              <RecordRow key={e.index} entry={e} />
            ))}
          </ul>
        )}
      </section>

      <div className="panel">
        <LogAudit shown={recent} figures={treasury ? { kind: "treasury", value: treasury } : undefined} />
      </div>
    </main>
  );
}
