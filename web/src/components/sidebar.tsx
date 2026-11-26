"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { GlassboxMark } from "./icons";

const GROUPS: { label: string; items: { href: string; label: string; glyph: string; match?: string }[] }[] = [
  {
    label: "Give and get help",
    items: [
      { href: "/donate", label: "Donate", glyph: "$" },
      { href: "/apply", label: "Apply", glyph: "+" },
      { href: "/track/demo", label: "Track", glyph: "→", match: "/track" },
      { href: "/appeal", label: "Appeal", glyph: "?" },
    ],
  },
  {
    label: "Check the record",
    items: [
      { href: "/rules", label: "Rules", glyph: "☰" },
      { href: "/explorer", label: "Ledger", glyph: "▤", match: "/explorer" },
      { href: "/verify", label: "Verify", glyph: "✓" },
      { href: "/fairness", label: "Fairness", glyph: "=" },
    ],
  },
  {
    label: "Run it",
    items: [
      { href: "/charity", label: "Charity", glyph: "◧" },
      { href: "/developers", label: "Developers", glyph: "<>" },
      { href: "/models", label: "Models", glyph: "◇" },
      { href: "/network", label: "Network", glyph: "⇄" },
    ],
  },
];

export function Sidebar() {
  const path = usePathname();
  return (
    <aside className="sidebar">
      <Link href="/" className="brand">
        <span
          aria-hidden
          style={{
            display: "inline-flex",
            width: 32,
            height: 32,
            alignItems: "center",
            justifyContent: "center",
            borderRadius: 8,
            background: "var(--blue-deep)",
            color: "#fff",
          }}
        >
          <GlassboxMark size={18} />
        </span>
        Glassbox
      </Link>
      <nav className="nav" aria-label="Main">
        {GROUPS.map((g) => (
          <div key={g.label} style={{ display: "contents" }}>
            <p className="label group-label">{g.label}</p>
            {g.items.map((n) => {
              const base = n.match ?? n.href;
              const active = path === base || path.startsWith(`${base}/`);
              return (
                <Link key={n.href} href={n.href} aria-current={active ? "page" : undefined}>
                  <span className="glyph" aria-hidden>
                    {n.glyph}
                  </span>
                  {n.label}
                </Link>
              );
            })}
          </div>
        ))}
      </nav>
    </aside>
  );
}
