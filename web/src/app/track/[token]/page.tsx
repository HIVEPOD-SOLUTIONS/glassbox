// Donor tracking page: shows donation -> decision -> payout and verifies every
// signature and inclusion proof in the browser (WASM verifier) against the
// checkpoint anchored on ME Network. Never cut this page.

export default async function TrackPage({ params }: { params: Promise<{ token: string }> }) {
  const { token } = await params;
  return (
    <main style={{ maxWidth: 720, margin: "4rem auto", padding: "0 1rem", fontFamily: "system-ui" }}>
      <h1>Your donation</h1>
      <p>Tracking token: <code>{token}</code></p>
      <p>TODO: fetch GET /track/{"{token}"} from the API, render the chain of records, add a Verify button.</p>
    </main>
  );
}
