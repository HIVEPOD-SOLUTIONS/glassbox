// Fairness dashboard: approval rates, payout times and appeal outcomes by region. Sample data.
import { APPEAL_STATS, REGIONS } from "@/lib/demo-data";

const pct = (a: number, b: number) => Math.round((a / b) * 100);

export default function FairnessPage() {
  const rates = REGIONS.map((r) => pct(r.approved, r.applications));
  const gap = Math.max(...rates) - Math.min(...rates);
  const slowest = Math.max(...REGIONS.map((r) => r.medianHours));

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Fairness</h1>
        <p className="support">
          Checked from the public ledger, so bias in the rules or in how applications are read shows up here. Sample data.
        </p>
      </div>

      <section className="panel stack-16" aria-labelledby="approval">
        <div className="panel-head">
          <h2 id="approval" className="section-heading">
            Approval rate by region
          </h2>
          <span className="caption num">{gap} point gap</span>
        </div>
        {REGIONS.map((r, i) => (
          <div key={r.name}>
            <div style={{ display: "flex", justifyContent: "space-between" }}>
              <span className="row-title">{r.name}</span>
              <span className="row-value">
                {rates[i]}% <span className="caption">({r.approved} of {r.applications})</span>
              </span>
            </div>
            <div className="bar" role="meter" aria-label={`${r.name} approval rate`} aria-valuemin={0} aria-valuemax={100} aria-valuenow={rates[i]}>
              <span style={{ width: `${rates[i]}%` }} />
            </div>
          </div>
        ))}
        {gap >= 10 && (
          <p className="small">A gap of 10 points or more is flagged for the programme lead to review.</p>
        )}
      </section>

      <div className="grid-2">
        <section className="panel stack-16" aria-labelledby="time">
          <h2 id="time" className="section-heading">
            Median hours to payout
          </h2>
          {REGIONS.map((r) => (
            <div key={r.name}>
              <div style={{ display: "flex", justifyContent: "space-between" }}>
                <span className="row-title">{r.name}</span>
                <span className="row-value">{r.medianHours} h</span>
              </div>
              <div className="bar">
                <span style={{ width: `${(r.medianHours / slowest) * 100}%` }} />
              </div>
            </div>
          ))}
        </section>

        <section className="panel stack-12" aria-labelledby="appeals">
          <h2 id="appeals" className="section-heading">
            Appeal outcomes
          </h2>
          <table className="table">
            <tbody>
              <tr><td>Opened</td><td>{APPEAL_STATS.opened}</td></tr>
              <tr><td>Decision upheld</td><td>{APPEAL_STATS.upheld}</td></tr>
              <tr><td>Decision overturned</td><td>{APPEAL_STATS.overturned}</td></tr>
              <tr><td>Still pending</td><td>{APPEAL_STATS.pending}</td></tr>
              <tr><td>Median days to resolve</td><td>{APPEAL_STATS.medianDays}</td></tr>
            </tbody>
          </table>
          <p className="caption">
            {pct(APPEAL_STATS.overturned, APPEAL_STATS.upheld + APPEAL_STATS.overturned)}% of resolved appeals were overturned.
          </p>
        </section>
      </div>
    </main>
  );
}
