import { Suspense } from "react";
import type { Metadata } from "next";
import { EnrollClient } from "./enroll-client";

// The link carries a secret; keep it out of the Referer header and out of search indexes.
export const metadata: Metadata = { title: "Add a passkey", referrer: "no-referrer", robots: { index: false, follow: false } };

export default function EnrollPage() {
  return (
    <Suspense fallback={<main className="col" style={{ paddingTop: 16 }}><p className="small">Loading</p></main>}>
      <EnrollClient />
    </Suspense>
  );
}
