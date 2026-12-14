"use client";

// "Try to break it": pick an attack and watch the checks that stop it. This is an illustration of the checks the
// gateway and the log perform, not a live system, and it says so on the panel.
import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import { usePrefersReducedMotion } from "./motion";

type Attack = {
  id: string;
  label: string;
  who: string;
  does: string;
  checks: string[];
  failAt: number; // index of the check that stops it
  verdict: string;
  logged: string;
  link?: { href: string; label: string };
};

const ATTACKS: Attack[] = [
  {
    id: "limit",
    label: "Pay more than the limit",
    who: "payments agent",
    does: "treasury.payout  $5,000",
    checks: ["A signed approval exists for this payment", "Amount is under the per-payment cap", "Amount is under the period cap"],
    failAt: 1,
    verdict: "Refused. The amount is over the cap in the agent's signed delegation.",
    logged: "Recorded as a gateway.block on the public log.",
  },
  {
    id: "approval",
    label: "Pay with no approval",
    who: "payments agent",
    does: "treasury.payout  $40  (no approval)",
    checks: ["A signed approval exists for this payment"],
    failAt: 0,
    verdict: "Refused. No signed approval matches this payment.",
    logged: "Recorded as a gateway.block on the public log.",
  },
  {
    id: "tool",
    label: "Use a tool it was never given",
    who: "support agent",
    does: "treasury.payout  (not in its delegation)",
    checks: ["The tool is listed in the agent's signed delegation"],
    failAt: 0,
    verdict: "Refused. That tool is not in the agent's delegation, so it cannot call it.",
    logged: "Recorded as a gateway.block on the public log.",
  },
  {
    id: "edit",
    label: "Edit a record afterwards",
    who: "anyone with database access",
    does: "change record #12, amount 40 → 4",
    checks: ["Recompute the record's hash", "Compare it with the hash in the log", "Compare the log with the anchored root"],
    failAt: 1,
    verdict: "Caught. The record no longer matches the log, and anyone can re-check it.",
    logged: "Nothing to take on trust: the check can run in your own browser.",
    link: { href: "/verify", label: "Open the verifier" },
  },
];

export function TryToBreak() {
  const reduced = usePrefersReducedMotion();
  const [id, setId] = useState(ATTACKS[0].id);
  const [run, setRun] = useState(0);
  const [step, setStep] = useState(0);
  const a = ATTACKS.find((x) => x.id === id) ?? ATTACKS[0];

  // The first run waits until the panel is on screen, so a visitor sees it happen rather than finding it finished.
  const root = useRef<HTMLDivElement>(null);
  const [seen, setSeen] = useState(false);
  useEffect(() => {
    const el = root.current;
    if (!el || typeof IntersectionObserver === "undefined") return setSeen(true);
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          setSeen(true);
          io.disconnect();
        }
      },
      { threshold: 0.4 },
    );
    io.observe(el);
    return () => io.disconnect();
  }, []);

  useEffect(() => {
    if (reduced) {
      setStep(a.failAt + 1);
      return;
    }
    setStep(0);
    if (!seen) return;
    const timers: number[] = [];
    for (let i = 1; i <= a.failAt + 1; i++) timers.push(window.setTimeout(() => setStep(i), 650 * i));
    return () => timers.forEach((t) => window.clearTimeout(t));
  }, [id, run, reduced, seen, a.failAt]);

  const done = step > a.failAt;
  return (
    <div ref={root} className="lp-break">
      <div className="lp-attacks" role="group" aria-label="Choose an attack">
        {ATTACKS.map((x) => (
          <button key={x.id} type="button" className={`lp-attack${x.id === id ? " on" : ""}`} aria-pressed={x.id === id} onClick={() => (x.id === id ? setRun((n) => n + 1) : setId(x.id))}>
            <span className="lp-attack-label">{x.label}</span>
            <span className="lp-attack-who">{x.who}</span>
          </button>
        ))}
      </div>

      <div className="lp-term" aria-live="polite">
        <div className="lp-term-bar">
          <span className="lp-tag">Illustration of the checks</span>
          <button type="button" className="lp-replay" onClick={() => setRun((n) => n + 1)}>
            Run again
          </button>
        </div>
        <p className="lp-term-cmd">
          <span className="lp-prompt">&gt;</span> {a.does}
        </p>
        <ul className="lp-checks">
          {a.checks.map((c, i) => {
            const revealed = step > i;
            // Once the attack has been stopped, the checks after the one that stopped it never run.
            const state = revealed ? (i < a.failAt ? "pass" : i === a.failAt ? "fail" : "skip") : done ? "skip" : i === step ? "running" : "waiting";
            return (
              <li key={c} className={`lp-check ${state}`}>
                <span className="lp-check-ico" aria-hidden>
                  {state === "pass" ? "✓" : state === "fail" ? "✕" : state === "running" ? "…" : "·"}
                </span>
                <span>{c}</span>
              </li>
            );
          })}
        </ul>
        {done && (
          <div className="lp-verdict" key={`${id}-${run}`}>
            <p className="lp-verdict-main">{a.verdict}</p>
            <p className="lp-verdict-sub">{a.logged}</p>
            {a.link && (
              <Link href={a.link.href} className="text-action">
                {a.link.label}
              </Link>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
