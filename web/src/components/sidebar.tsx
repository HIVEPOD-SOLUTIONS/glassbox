"use client";

// Dashboard sidebar: charity at the top, grouped collapsible sections, staff account at the bottom.
// Arrangement follows the CoinCircuit business dashboard; colours stay on the Bluvfi tokens.
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useState, type ReactNode } from "react";
import { NavIcon } from "./nav-icons";

type Item = { href: string; label: string; icon: () => ReactNode; match?: string };
type Group = { id: string; label: string; icon: () => ReactNode; items: Item[] };
type Entry = Item | Group;

const isGroup = (e: Entry): e is Group => "items" in e;

const MAIN: Entry[] = [
  { href: "/", label: "Home", icon: NavIcon.home },
  { href: "/charity", label: "Dashboard", icon: NavIcon.dashboard },
  {
    id: "aid",
    label: "Aid",
    icon: NavIcon.aid,
    items: [
      { href: "/find-help", label: "Find help", icon: NavIcon.find },
      { href: "/donate", label: "Donate", icon: NavIcon.donate },
      { href: "/apply", label: "Apply", icon: NavIcon.apply },
      { href: "/track", label: "Track a donation", icon: NavIcon.track, match: "/track" },
      { href: "/appeal", label: "Appeals", icon: NavIcon.appeal },
      { href: "/settings", label: "Contact settings", icon: NavIcon.bell },
    ],
  },
  {
    id: "programme",
    label: "Programme",
    icon: NavIcon.programme,
    items: [
      { href: "/rules", label: "Rules", icon: NavIcon.rules },
      { href: "/fairness", label: "Fairness", icon: NavIcon.fairness },
    ],
  },
  {
    id: "trust",
    label: "Trust",
    icon: NavIcon.trust,
    items: [
      { href: "/explorer", label: "Ledger", icon: NavIcon.ledger },
      { href: "/verify", label: "Verify", icon: NavIcon.verify },
      { href: "/models", label: "Models", icon: NavIcon.models },
      { href: "/network", label: "Network", icon: NavIcon.network },
    ],
  },
];

const FOOT: Item[] = [{ href: "/developers", label: "Developers", icon: NavIcon.developers }];

function isActive(path: string, item: Item) {
  const base = item.match ?? item.href;
  if (base === "/") return path === "/";
  // /charity/rules/new belongs to Rules, not the dashboard
  if (base === "/charity") return path === "/charity";
  return path === base || path.startsWith(`${base}/`);
}

function NavLink({ item, path, nested }: { item: Item; path: string; nested?: boolean }) {
  const active = isActive(path, item) || (item.href === "/rules" && path.startsWith("/charity/rules"));
  return (
    <Link
      href={item.href}
      className={`side-link${nested ? " nested" : ""}`}
      aria-current={active ? "page" : undefined}
      title={item.label}
    >
      <span className="side-icon">{item.icon()}</span>
      <span className="side-text">{item.label}</span>
    </Link>
  );
}

export function Sidebar({ collapsed }: { collapsed: boolean }) {
  const path = usePathname();
  const [open, setOpen] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(
      MAIN.filter(isGroup).map((g) => [g.id, true]),
    ),
  );

  return (
    <div className="side-inner">
      <Link href="/charity" className="org" title="Demo charity">
        <span className="org-mark" aria-hidden>
          D
        </span>
        <span className="side-text org-text">
          <span className="org-name">Demo charity</span>
          <span className="org-id">ID 01JFDEMO</span>
        </span>
      </Link>

      <nav className="side-nav" aria-label="Main">
        {MAIN.map((e) => {
          if (!isGroup(e)) return <NavLink key={e.href} item={e} path={path} />;
          const hasActive = e.items.some((i) => isActive(path, i));
          const expanded = collapsed || open[e.id] || hasActive;
          return (
            <div key={e.id} className="side-group">
              <button
                type="button"
                className={`side-link side-group-head${hasActive ? " has-active" : ""}`}
                aria-expanded={expanded}
                aria-controls={`grp-${e.id}`}
                onClick={() => setOpen({ ...open, [e.id]: !open[e.id] })}
                title={e.label}
              >
                <span className="side-icon">{e.icon()}</span>
                <span className="side-text">{e.label}</span>
                <span className={`side-chevron${expanded ? " up" : ""}`}>{NavIcon.chevron()}</span>
              </button>
              {expanded && (
                <div id={`grp-${e.id}`} className="side-children">
                  {e.items.map((i) => (
                    <NavLink key={i.href} item={i} path={path} nested />
                  ))}
                </div>
              )}
            </div>
          );
        })}

        <div className="side-divider" role="separator" />
        {FOOT.map((i) => (
          <NavLink key={i.href} item={i} path={path} />
        ))}
      </nav>

      <div className="account" title="Programme lead (sample account)">
        <span className="avatar" aria-hidden>
          PL
        </span>
        <span className="side-text account-text">
          <span className="account-name">Programme lead</span>
          <span className="account-role">Signer, sample account</span>
        </span>
      </div>
    </div>
  );
}
