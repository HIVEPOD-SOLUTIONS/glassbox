"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { GlassboxMark } from "./icons";

const NAV = [
  { href: "/apply", label: "Apply" },
  { href: "/track/demo", label: "Track" },
  { href: "/charity", label: "Charity" },
  { href: "/explorer", label: "Explorer" },
];

export function Header() {
  const path = usePathname();
  return (
    <header className="col-wide header">
      <Link href="/" className="brand">
        <GlassboxMark />
        Glassbox
      </Link>
      <nav className="nav" aria-label="Main">
        {NAV.map((n) => {
          const active = path === n.href || (n.href.startsWith("/track") && path.startsWith("/track"));
          return (
            <Link key={n.href} href={n.href} aria-current={active ? "page" : undefined}>
              {n.label}
            </Link>
          );
        })}
      </nav>
    </header>
  );
}
