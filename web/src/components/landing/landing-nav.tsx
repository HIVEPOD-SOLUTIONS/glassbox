"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { GlassboxMark } from "../icons";

const LINKS = [
  ["How it works", "#how"],
  ["Try to break it", "#break"],
  ["Live proof", "#proof"],
  ["Who it's for", "#who"],
] as const;

/** Sticky top bar: gains a border and blur once the page scrolls. */
export function LandingNav() {
  const [scrolled, setScrolled] = useState(false);
  useEffect(() => {
    const on = () => setScrolled(window.scrollY > 8);
    on();
    window.addEventListener("scroll", on, { passive: true });
    return () => window.removeEventListener("scroll", on);
  }, []);
  return (
    <header className={`lp-nav${scrolled ? " scrolled" : ""}`}>
      <div className="lp-wrap lp-nav-in">
        <Link href="/" className="brand">
          <span className="brand-mark" aria-hidden>
            <GlassboxMark size={16} />
          </span>
          Glassbox
        </Link>
        <nav aria-label="Sections" className="lp-nav-links">
          {LINKS.map(([label, href]) => (
            <a key={href} href={href}>
              {label}
            </a>
          ))}
        </nav>
        <div className="lp-nav-cta">
          <Link href="/charity" className="lp-nav-staff">
            Staff sign in
          </Link>
          <Link href="/donate" className="btn btn-primary btn-compact">
            Donate
          </Link>
        </div>
      </div>
    </header>
  );
}
