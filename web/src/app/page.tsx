import Link from "next/link";
import "./landing.css";
import { RecordRow } from "@/components/record-row";
import { LogAudit } from "@/components/log-audit";
import { LandingNav } from "@/components/landing/landing-nav";
import { HeroChain } from "@/components/landing/hero-chain";
import { TryToBreak } from "@/components/landing/try-to-break";
import { Audiences } from "@/components/landing/audiences";
import { CountUp, Reveal } from "@/components/landing/motion";
import { getTreasury, recentEntries } from "@/lib/api";

const PRINCIPLES = [
  {
    n: "01",
    title: "A signed rule decides",
    text: "AI only reads the application. A published rule, signed by a named person, makes the decision.",
  },
  {
    n: "02",
    title: "Agents stay inside signed limits",
    text: "Every payment must match a signed approval and stay under its caps, or the gateway refuses it.",
  },
  {
    n: "03",
    title: "Every step has a receipt",
    text: "Decisions, payouts and blocked attacks go on a public log anchored on ME Network.",
  },
] as const;

export const dynamic = "force-dynamic";

export default async function Home() {
  const [treasury, log] = await Promise.all([getTreasury(), recentEntries(4)]);
  const recent = log?.entries ?? [];
  return (
    <div className="lp">
      <LandingNav />

      <main>
        <section className="lp-hero lp-wrap" aria-labelledby="hero-title">
          <div className="lp-hero-copy">
            <p className="lp-eyebrow lp-rise" style={{ ["--d" as string]: 0 }}>
              Open-source aid you can audit
            </p>
            <h1 id="hero-title" className="lp-h1 lp-rise" style={{ ["--d" as string]: 80 }}>
              Aid you can <span className="lp-mark">check.</span>
            </h1>
            <p className="lp-lead lp-rise" style={{ ["--d" as string]: 180 }}>
              Every rule, decision, agent action and payout has a signed receipt on a public log. Nothing to take on trust, because anyone can verify it.
            </p>
            <div className="lp-cta lp-rise" style={{ ["--d" as string]: 280 }}>
              <Link href="/donate" className="btn btn-primary">
                Donate
              </Link>
              <Link href="/find-help" className="btn btn-secondary">
                Find help
              </Link>
              <Link href="/explorer" className="text-action">
                Browse the public ledger
              </Link>
            </div>
          </div>
          <div className="lp-hero-art lp-rise" style={{ ["--d" as string]: 200 }}>
            <HeroChain />
          </div>
        </section>

        <section id="how" className="lp-sec lp-wrap" aria-labelledby="how-title">
          <Reveal>
            <p className="lp-eyebrow">How it works</p>
            <h2 id="how-title" className="lp-h2">
              Three rules nobody can quietly bend
            </h2>
          </Reveal>
          <ul className="lp-cards">
            {PRINCIPLES.map((p, i) => (
              <li key={p.n}>
                <Reveal delay={i * 90} className="lp-card-wrap">
                  <article className="lp-card">
                    <span className="lp-card-n">{p.n}</span>
                    <h3 className="lp-card-t">{p.title}</h3>
                    <p className="lp-card-p">{p.text}</p>
                  </article>
                </Reveal>
              </li>
            ))}
          </ul>
        </section>

        <section id="break" className="lp-sec lp-wrap" aria-labelledby="break-title">
          <Reveal>
            <p className="lp-eyebrow">Try to break it</p>
            <h2 id="break-title" className="lp-h2">
              Pick an attack. Watch what stops it.
            </h2>
            <p className="lp-sub">The checks below are the real ones the gateway and the log perform. The run itself is an illustration.</p>
          </Reveal>
          <Reveal delay={80}>
            <TryToBreak />
          </Reveal>
        </section>

        <section id="proof" className="lp-sec lp-wrap" aria-labelledby="proof-title">
          <Reveal>
            <p className="lp-eyebrow">Live proof</p>
            <h2 id="proof-title" className="lp-h2">
              The numbers come from the log, not from us
            </h2>
          </Reveal>
          <Reveal delay={60}>
            <div className="lp-stats">
              <div className="lp-stat">
                <span className="lp-stat-k">Donated so far</span>
                <span className="lp-stat-v num">{treasury ? <CountUp value={treasury.donated} /> : "—"}</span>
              </div>
              <div className="lp-stat">
                <span className="lp-stat-k">Paid out so far</span>
                <span className="lp-stat-v num">{treasury ? <CountUp value={treasury.paid_out} /> : "—"}</span>
              </div>
            </div>
            {!treasury && <p className="small lp-note">The Glassbox service is not reachable right now.</p>}
          </Reveal>
          <Reveal delay={100}>
            <div className="panel lp-recent">
              <div className="panel-head">
                <h3 className="section-heading">Recent records</h3>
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
            </div>
            <div className="panel lp-audit">
              <LogAudit shown={recent} figures={treasury ? { kind: "treasury", value: treasury } : undefined} />
            </div>
          </Reveal>
        </section>

        <section id="who" className="lp-sec lp-wrap" aria-labelledby="who-title">
          <Reveal>
            <p className="lp-eyebrow">Who it's for</p>
            <h2 id="who-title" className="lp-h2">
              One log, three ways in
            </h2>
          </Reveal>
          <Reveal delay={80}>
            <Audiences />
          </Reveal>
        </section>

        <section className="lp-final lp-wrap" aria-labelledby="final-title">
          <Reveal>
            <h2 id="final-title" className="lp-h2">
              Don't trust it. Check it.
            </h2>
            <div className="lp-cta lp-cta-center">
              <Link href="/verify" className="btn btn-primary">
                Verify a record
              </Link>
              <Link href="/donate" className="btn btn-secondary">
                Donate
              </Link>
            </div>
          </Reveal>
        </section>
      </main>

      <footer className="lp-foot lp-wrap">
        <p className="caption">Glassbox is open source under Apache-2.0.</p>
        <nav aria-label="Footer" className="lp-foot-links">
          <Link href="/explorer">Ledger</Link>
          <Link href="/verify">Verify</Link>
          <Link href="/developers">Developers</Link>
          <Link href="/charity">Staff sign in</Link>
        </nav>
      </footer>
    </div>
  );
}
