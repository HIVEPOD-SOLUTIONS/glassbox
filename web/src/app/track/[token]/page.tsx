// Donor tracking page. Never cut: shows donation -> decision -> payout -> anchor,
// and checks each record in the browser.
import Link from "next/link";
import { HeroAmount } from "@/components/amount";
import { getTracking } from "@/lib/demo-data";
import { formatUsd } from "@/lib/format";
import { TrackVerifier } from "./verifier";

export default async function TrackPage({ params }: { params: Promise<{ token: string }> }) {
  const { token } = await params;
  const t = getTracking(token);

  if (!t) {
    return (
      <main className="col stack-16" style={{ paddingTop: 24 }}>
        <h1 className="page-heading">Tracking link not found</h1>
        <p className="support">Check the link in your donation receipt. Links are case-sensitive.</p>
        <Link href="/track/demo" className="btn btn-secondary btn-block">
          Open the sample donation
        </Link>
      </main>
    );
  }

  return (
    <main className="col stack-24">
      <section>
        <HeroAmount value={t.amount} label="Your donation" />
        <p className="caption num" style={{ textAlign: "center", marginTop: -20 }}>
          {t.program}. {formatUsd(t.paidOut)} of it has reached a recipient. Sample data.
        </p>
      </section>
      <TrackVerifier entries={t.entries} />
    </main>
  );
}
