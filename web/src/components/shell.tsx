"use client";

// App frame: sidebar (collapsible rail on desktop, drawer on phones), top bar, rounded content frame.
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useState, type ReactNode } from "react";
import { Sidebar } from "./sidebar";
import { NavIcon } from "./nav-icons";
import { GlassboxMark } from "./icons";
import { staffCall } from "@/lib/staff";

const KEY = "glassbox.sidebar.collapsed";

export function Shell({ children }: { children: ReactNode }) {
  const path = usePathname();
  const [collapsed, setCollapsed] = useState(false);
  const [drawer, setDrawer] = useState(false);

  useEffect(() => {
    try {
      setCollapsed(localStorage.getItem(KEY) === "1");
    } catch {}
  }, []);

  useEffect(() => setDrawer(false), [path]);

  useEffect(() => {
    if (!drawer) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setDrawer(false);
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [drawer]);

  function toggleRail() {
    const next = !collapsed;
    setCollapsed(next);
    try {
      localStorage.setItem(KEY, next ? "1" : "0");
    } catch {}
  }

  const [pending, setPending] = useState(0);
  useEffect(() => {
    // Only signed-in reviewers get a count; everyone else sees none.
    staffCall<unknown[]>("/v1/review-queue").then((q) => setPending(q.length), () => setPending(0));
  }, [path]);

  return (
    <div className={`shell${collapsed ? " collapsed" : ""}${drawer ? " drawer-open" : ""}`}>
      <aside className="sidebar" id="sidebar" aria-label="Sidebar">
        <div className="drawer-head">
          <Link href="/" className="brand">
            <span className="brand-mark" aria-hidden>
              <GlassboxMark size={16} />
            </span>
            Glassbox
          </Link>
          <button type="button" className="icon-btn" onClick={() => setDrawer(false)} aria-label="Close menu">
            {NavIcon.close()}
          </button>
        </div>
        <Sidebar collapsed={collapsed} />
      </aside>
      {drawer && <div className="scrim" onClick={() => setDrawer(false)} aria-hidden />}

      <div className="main-area">
        <header className="topbar">
          <button
            type="button"
            className="icon-btn rail-toggle"
            onClick={toggleRail}
            aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
            aria-controls="sidebar"
            aria-expanded={!collapsed}
          >
            {NavIcon.panel()}
          </button>
          <button
            type="button"
            className="icon-btn drawer-toggle"
            onClick={() => setDrawer(true)}
            aria-label="Open menu"
            aria-controls="sidebar"
            aria-expanded={drawer}
          >
            {NavIcon.menu()}
          </button>
          <Link href="/" className="brand topbar-brand">
            Glassbox
          </Link>

          <div className="topbar-right">
            <Link
              href="/charity"
              className="icon-btn bell"
              aria-label={pending ? `${pending} case waiting for review` : "No cases waiting for review"}
              title="Review queue"
            >
              {NavIcon.bell()}
              {pending > 0 && <span className="count">{pending}</span>}
            </Link>
            <span className="env-pill" title="Connected to a development stack. Payouts and anchoring are simulated.">
              Dev stack
            </span>
          </div>
        </header>

        <div className="frame">{children}</div>
      </div>
    </div>
  );
}
