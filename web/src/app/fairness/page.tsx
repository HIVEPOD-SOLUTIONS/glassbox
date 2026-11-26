// Fairness: approval rates, reasons for refusal, payout times and appeal outcomes, all recomputed from the public log.
import { allEntries } from "@/lib/api";
import { duration, fairness } from "@/lib/stats";
import { InfoIcon } from "@/components/icons";
import { LogAudit } from "@/components/log-audit";

export const dynamic = "force-dynamic";

const pct = (a: number, b: number) => (b ? Math.round((a / b) * 100) : 0);

export default async function FairnessPage() {
  const log = await allEntries();
  if (!log) {
    return (
      <main className="col stack-16" style={{ paddingTop: 16 }}>
        <h1 className="page-heading">Fairness</h1>
        <p className="support">The log is not reachable right now.</p>
      </main>
    );
  }
  const f = fairness(log);
  const resolved = f.appeals.upheld + f.appeals.overturned;

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Fairness</h1>
        <p className="support">
          Every figure here is recomputed from {log.length} public log records, so anyone can check it, and a rule that treats
          people unequally shows up here.
        </p>
      </div>

      <div className="panel">
        <LogAudit figures={{ kind: "fairness", value: f }} />
      </div>

      <section className="panel stack-16" aria-labelledby="approval">
        <div className="panel-head">
          <h2 id="approval" className="section-heading">Decisions</h2>
          <span className="caption num">{f.cases} cases</span>
        </div>
        {f.cases === 0 ? (
          <p className="small">No decisions have been logged yet.</p>
        ) : (
          <>
            <div style={{ display: "flex", justifyContent: "space-between" }}>
              <span className="row-title">Approved</span>
              <span className="row-value">{pct(f.approved, f.cases)}% <span className="caption">({f.approved} of {f.cases})</span></span>
            </div>
            <div className="bar" role="meter" aria-label="Approval rate" aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct(f.approved, f.cases)}>
              <span style={{ width: `${pct(f.approved, f.cases)}%` }} />
            </div>
            <p className="small">{f.reviewed} decision{f.reviewed === 1 ? " was" : "s were"} checked by a named staff member before payment.</p>
          </>
        )}
      </section>

      <div className="grid-2">
        <section className="panel stack-12" aria-labelledby="reasons">
          <h2 id="reasons" className="section-heading">Why cases were declined</h2>
          {f.denialReasons.length === 0 ? (
            <p className="small">No declined cases.</p>
          ) : (
            <table className="table">
              <tbody>
                {f.denialReasons.map(([r, n]) => (
                  <tr key={r}><td>{r.replace(/_/g, " ")}</td><td>{n}</td></tr>
                ))}
              </tbody>
            </table>
          )}
          <p className="caption">If one reason dominates, the rule may be too strict or the facts too often misread.</p>
        </section>

        <section className="panel stack-12" aria-labelledby="time">
          <h2 id="time" className="section-heading">Time to payout</h2>
          <table className="table">
            <tbody>
              <tr><td>Paid so far</td><td>{f.paid}</td></tr>
              <tr><td>Median, decision to payment</td><td>{duration(f.medianPayoutMinutes)}</td></tr>
            </tbody>
          </table>
        </section>
      </div>

      <section className="panel stack-12" aria-labelledby="appeals">
        <h2 id="appeals" className="section-heading">Appeal outcomes</h2>
        <table className="table">
          <tbody>
            <tr><td>Opened</td><td>{f.appeals.opened}</td></tr>
            <tr><td>Decision upheld</td><td>{f.appeals.upheld}</td></tr>
            <tr><td>Decision overturned</td><td>{f.appeals.overturned}</td></tr>
            <tr><td>Still pending</td><td>{f.appeals.pending}</td></tr>
            <tr><td>Median time to resolve</td><td>{duration(f.appeals.medianResolveMinutes)}</td></tr>
          </tbody>
        </table>
        {resolved > 0 && <p className="caption">{pct(f.appeals.overturned, resolved)}% of resolved appeals were overturned.</p>}
      </section>

      <p className="notice">
        <InfoIcon />
        <span>
          There is no breakdown by region or any personal trait, because Glassbox does not record them: collecting them would
          mean putting personal data on a public log. A charity that wants this analysis must do it privately and publish the result.
        </span>
      </p>
    </main>
  );
}
