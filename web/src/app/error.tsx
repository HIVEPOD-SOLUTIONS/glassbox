"use client";

export default function ErrorPage({ reset }: { error: Error; reset: () => void }) {
  return (
    <main className="col stack-16" style={{ paddingTop: 24 }} role="alert">
      <h1 className="page-heading">Something went wrong</h1>
      <p className="support">Nothing was changed. Try again, and if it keeps happening tell the charity.</p>
      <button className="btn btn-primary btn-block" onClick={reset}>
        Try again
      </button>
    </main>
  );
}
