// Network health: the log, its signer, its anchors and the services around it, measured now.
import { API_BASE, LOG_BASE, getCheckpoint, getNetwork, recentEntries } from "@/lib/api";
import { CheckIcon, ClockIcon, BlockIcon } from "@/components/icons";
import { formatTs } from "@/lib/format";
import { LogAudit } from "@/components/log-audit";

export const dynamic = "force-dynamic";

/** How many of the newest anchors this page fetches and checks. A count equal to this means "at least this many", not the total. */
const ANCHORS_SHOWN = 50;

async function up(url: string) {
  try {
    return (await fetch(url, { cache: "no-store", signal: AbortSignal.timeout(2500) })).ok;
  } catch {
    return false;
  }
}

export default async function NetworkPage() {
  const gateway = process.env.GATEWAY_URL ?? "http://localhost:8082";
  const [cp, anchors, logUp, apiUp, gwUp, net, lastPayout] = await Promise.all([
    getCheckpoint(),
    recentEntries(ANCHORS_SHOWN, "checkpoint.anchor"),
    up(`${LOG_BASE}/healthz`),
    up(`${API_BASE}/healthz`),
    up(`${gateway}/healthz`),
    getNetwork(),
    recentEntries(1, "payout.sent"),
  ]);
  const chain = net?.chain ?? null;
  const blockAge = chain?.block_time ? Math.max(0, Math.round((Date.now() - Date.parse(chain.block_time)) / 1000)) : null;
  const payout = lastPayout?.entries[0];
  const last = anchors?.entries[0];
  const lag = cp && last ? cp.size - Number(last.record.body.log_size) : null;
  const rows = [
    { name: "Transparency log", detail: cp ? `${cp.size} records, signer ${cp.signer.slice(0, 22)}…` : "", ok: logUp },
    { name: "Case API and rules engine", detail: "", ok: apiUp },
    { name: "Tool gateway", detail: "", ok: gwUp },
    ...(chain
      ? [{
          name: "Meta Earth chain",
          detail: chain.reachable ? `${chain.chain_id}, block ${chain.height}${blockAge !== null ? `, ${blockAge} s old` : ""}` : `${chain.chain_id}: the node did not answer`,
          ok: chain.reachable,
        }]
      : []),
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

      {chain ? (
        <section className="panel stack-12" aria-labelledby="contracts">
          <h2 id="contracts" className="section-heading">Contracts on {chain.chain_id}</h2>
          <p className="small">
            Money is held and paid by these contracts, not by the website. Each address is public: open one to read it straight from the chain&apos;s own node.
            Payouts go through the {net?.payout_rail === "me" ? "treasury contract" : `${net?.payout_rail} rail`}
            {payout ? `; the last payment was recorded ${formatTs(payout.record.ts)}.` : "; no payment has been recorded yet."}
          </p>
          <ul className="rows">
            {chain.contracts.map((c) => (
              <li key={c.address} className="row">
                <div className="row-main">
                  <p className="row-title">{c.role}</p>
                  <p className="caption mono" style={{ overflowWrap: "anywhere" }}>{c.address}</p>
                </div>
                <a className="text-action" href={`${chain.rest_url.replace(/\/$/, "")}/cosmwasm/wasm/v1/contract/${c.address}`} target="_blank" rel="noreferrer">
                  Read it on the chain
                </a>
              </li>
            ))}
          </ul>
        </section>
      ) : (
        <section className="panel stack-8">
          <h2 className="section-heading">Chain</h2>
          <p className="small">
            {net
              ? "No chain is configured on this deployment: payouts and anchors are simulated."
              : "The case API did not answer with its network details just now, so the chain and its contracts are not shown. Try again in a moment."}
          </p>
        </section>
      )}

      <section className="panel stack-12" aria-labelledby="anchor">
        <h2 id="anchor" className="section-heading">Anchoring</h2>
        {last ? (
          <>
            <p className="small">
              Latest checkpoint anchored on <strong>{String(last.record.body.chain)}</strong> at {formatTs(last.record.ts)}: {String(last.record.body.log_size)} records, tx{" "}
              <span className="mono">{String(last.record.body.tx_hash)}</span>.
            </p>
            <p className="caption">{lag === 0 ? "The anchor covers the whole log." : `${lag} newer record(s) are not anchored yet.`}{" "}
              {anchors && (anchors.entries.length >= ANCHORS_SHOWN ? `The ${ANCHORS_SHOWN} most recent anchors are checked below.` : `${anchors.entries.length} anchor(s) so far.`)}</p>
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
        <LogAudit shown={anchors?.entries ?? []} anchors={anchors?.entries ?? []} />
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
