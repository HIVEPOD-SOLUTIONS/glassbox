import Link from "next/link";

export default function Home() {
  return (
    <main style={{ maxWidth: 720, margin: "4rem auto", padding: "0 1rem", fontFamily: "system-ui" }}>
      <h1>Glassbox</h1>
      <p>Aid you can check. Every rule, decision, agent action and payout has a signed receipt.</p>
      <ul>
        <li><Link href="/apply">Apply for support</Link> (recipient)</li>
        <li><Link href="/charity">Charity dashboard</Link></li>
        <li><Link href="/explorer">Ledger explorer</Link></li>
        <li>Donors: open the tracking link you received</li>
      </ul>
    </main>
  );
}
