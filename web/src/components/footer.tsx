"use client";

import { usePathname } from "next/navigation";

export function Footer() {
  // The landing page has its own footer.
  if (usePathname() === "/") return null;
  return (
    <footer className="col-wide footer">
      <p className="caption">Glassbox is open source under Apache-2.0. Every figure on these pages is sample data.</p>
    </footer>
  );
}
