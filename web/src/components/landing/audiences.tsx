"use client";

import Link from "next/link";
import { useRef, useState, type KeyboardEvent } from "react";

const TABS = [
  {
    id: "donors",
    label: "Donors",
    title: "See where every gift goes",
    text: "Give to the pool, then follow your gift to the people it paid, with a receipt you can verify yourself.",
    links: [
      { href: "/donate", label: "Donate", primary: true },
      { href: "/track", label: "Track a donation" },
    ],
  },
  {
    id: "applicants",
    label: "Applicants",
    title: "Apply, and see why",
    text: "A published rule decides your case, and you can read the rule. If you disagree, you can appeal. You choose whether to hear back by text, by email, or not at all.",
    links: [
      { href: "/apply", label: "Apply for support", primary: true },
      { href: "/find-help", label: "Find help" },
      { href: "/appeal", label: "Appeal a decision" },
    ],
  },
  {
    id: "charities",
    label: "Charities",
    title: "Run it with your own rules",
    text: "Staff sign in with their own passkeys, so every action carries a name. Two people publish a rule, agents stay inside limits you sign, and the log keeps the proof.",
    links: [
      { href: "/charity", label: "Open the dashboard", primary: true },
      { href: "/rules", label: "Read the rules" },
      { href: "/developers", label: "For developers" },
    ],
  },
] as const;

/** Three audiences, one panel. Arrow keys move between tabs. */
export function Audiences() {
  const [i, setI] = useState(0);
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  function onKey(e: KeyboardEvent) {
    const move = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (!move && e.key !== "Home" && e.key !== "End") return;
    e.preventDefault();
    const next = e.key === "Home" ? 0 : e.key === "End" ? TABS.length - 1 : (i + move + TABS.length) % TABS.length;
    setI(next);
    refs.current[next]?.focus();
  }
  const t = TABS[i];
  return (
    <div className="lp-aud">
      <div className="lp-tabs" role="tablist" aria-label="Who Glassbox is for" onKeyDown={onKey}>
        {TABS.map((x, n) => (
          <button
            key={x.id}
            ref={(el) => {
              refs.current[n] = el;
            }}
            id={`aud-tab-${x.id}`}
            role="tab"
            type="button"
            aria-selected={n === i}
            aria-controls={`aud-panel-${x.id}`}
            tabIndex={n === i ? 0 : -1}
            className={`lp-tab${n === i ? " on" : ""}`}
            onClick={() => setI(n)}
          >
            {x.label}
          </button>
        ))}
      </div>
      <div key={t.id} id={`aud-panel-${t.id}`} role="tabpanel" aria-labelledby={`aud-tab-${t.id}`} className="lp-aud-panel">
        <h3 className="lp-aud-title">{t.title}</h3>
        <p className="lp-aud-text">{t.text}</p>
        <div className="lp-aud-links">
          {t.links.map((l) => (
            <Link key={l.href} href={l.href} className={"primary" in l && l.primary ? "btn btn-primary" : "btn btn-secondary"}>
              {l.label}
            </Link>
          ))}
        </div>
      </div>
    </div>
  );
}
