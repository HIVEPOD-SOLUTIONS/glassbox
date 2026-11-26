// Network health: the log, its signer, its anchors and the services around it, measured now.
import { API_BASE, LOG_BASE, getCheckpoint, recentEntries } from "@/lib/api";
import { CheckIcon, ClockIcon, BlockIcon } from "@/components/icons";
import { formatTs } from "@/lib/format";
import { LogAudit } from "@/components/log-audit";

export const dynamic = "force-dynamic";

async function up(url: string) {
  try {
    return (await fetch(url, { cache: "no-store", signal: AbortSignal.timeout(2500) })).ok;
  } catch {
    return false;
  }
}

export default async function NetworkPage() {
  const gateway = process.env.GATEWAY_URL ?? "http://localhost:8082";
  const [cp, anchors, logUp, apiUp, gwUp] = await Promise.all([
    getCheckpoint(),
    recentEntries(50, "checkpoint.anchor"),
    up(`${LOG_BASE}/healthz`),
    up(`${API_BASE}/healthz`),
    up(`${gateway}/healthz`),
  ]);
  const last = anchors?.entries[0];
  const lag = cp && last ? cp.size - Number(last.record.body.log_size) : null;
  const rows = [
    { name: "Transparency log", detail: cp ? `${cp.size} records, signer ${cp.signer.slice(0, 22)}…` : "", ok: logUp },
    { name: "Case API and rules engine", detail: "", ok: apiUp },
    { name: "Tool gateway", detail: "", ok: gwUp },
  ];

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Network</h1>
        <p className="support">What is running right now, checked live when you opened this page.</p>
      </div>

      <section className="panel">
        <ul className="rows">
          {rows.map((r) => (
            <li key={r.name} className="row">
              <div className="row-main">
                <p className="row-title">{r.name}</p>
                {r.detail && <p className="caption mono">{r.detail}</p>}
              </div>
              {r.ok ? (
                <span className="status status-ok"><CheckIcon size={14} />Up</span>
              ) : (
                <span className="status status-error"><BlockIcon size={14} />Not reachable</span>
              )}
            </li>
          ))}
        </ul>
      </section>

      <section className="panel stack-12" aria-labelledby="anchor">
        <h2 id="anchor" className="section-heading">Anchoring</h2>
        {last ? (
          <>
            <p className="small">
              Latest checkpoint anchored on <strong>{String(last.record.body.chain)}</strong> at {formatTs(last.record.ts)}: {String(last.record.body.log_size)} records, tx{" "}
              <span className="mono">{String(last.record.body.tx_hash)}</span>.
            </p>
            <p className="caption">{lag === 0 ? "The anchor covers the whole log." : `${lag} newer record(s) are not anchored yet.`} {anchors && `${anchors.entries.length} anchor(s) so far.`}</p>
            {["mock"].includes(String(last.record.body.chain)) && (
              <p className="status status-quiet"><ClockIcon />This is a simulated chain: nothing is recorded outside this log.</p>
            )}
          </>
        ) : (
          <p className="small">No checkpoint has been anchored yet.</p>
        )}
      </section>

      <section className="panel stack-8" aria-labelledby="audit">
        <h2 id="audit" className="section-heading">Checked in your browser</h2>
        <LogAudit shown={(anchors?.entries ?? []).map((e) => ({ index: e.index, leaf_hash: e.leaf_hash }))} anchors />
      </section>

      <section className="panel stack-8">
        <h2 className="section-heading">Independent mirrors</h2>
        <p className="small">
          None are registered. A mirror re-fetches the log&apos;s immutable tiles and checks every checkpoint against the last, so the record survives
          if one operator goes offline. The log already serves the tiles and consistency proofs a mirror needs.
        </p>
      </section>
    </main>
  );
}
