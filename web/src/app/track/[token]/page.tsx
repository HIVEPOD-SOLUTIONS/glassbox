// Donor tracking page. Never cut: shows donation -> decision -> payout -> anchor,
// and checks each record in the browser.
import Link from "next/link";
import { HeroAmount } from "@/components/amount";
import { getTracking } from "@/lib/api";
import { formatUsd } from "@/lib/format";
import { TrackVerifier } from "./verifier";

export const dynamic = "force-dynamic";

export default async function TrackPage({ params }: { params: Promise<{ token: string }> }) {
  const { token } = await params;
  const t = await getTracking(token);

  if (!t) {
    return (
      <main className="col stack-16" style={{ paddingTop: 24 }}>
        <h1 className="page-heading">Tracking link not found</h1>
        <p className="support">Check the link in your donation receipt. Links are case-sensitive.</p>
        <Link href="/explorer" className="btn btn-secondary btn-block">
          Browse the public ledger
        </Link>
      </main>
    );
  }

  const entries = t.anchor ? [...t.entries, t.anchor] : t.entries;
  return (
    <main className="col stack-24">
      <section>
        <HeroAmount value={t.donation.amount} label="Your donation" />
        <p className="caption num" style={{ marginTop: -12 }}>
          {t.donation.program}. {formatUsd(t.paid_out)} of it has reached a recipient.
        </p>
      </section>
      <TrackVerifier entries={entries} approvals={t.approvals ?? []} />
    </main>
  );
}
