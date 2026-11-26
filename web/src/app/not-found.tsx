import Link from "next/link";

export default function NotFound() {
  return (
    <main className="col stack-16" style={{ paddingTop: 24 }}>
      <h1 className="page-heading">Page not found</h1>
      <p className="support">That page or record does not exist.</p>
      <Link href="/explorer" className="btn btn-secondary btn-block">
        Browse the ledger
      </Link>
    </main>
  );
}
