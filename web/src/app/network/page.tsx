// Network health: independent log mirrors and inference nodes. Sample data.
import { NODES } from "@/lib/demo-data";
import { CheckIcon, ClockIcon } from "@/components/icons";

export default function NetworkPage() {
  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Network</h1>
        <p className="support">
          Independent operators mirror the log, so the record survives if any one party goes offline. Sample data.
        </p>
      </div>

      <section className="panel">
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>Node</th>
                <th>Kind</th>
                <th>Operator</th>
                <th>Uptime</th>
                <th>Verified</th>
                <th>Status</th>
              </tr>
            </thead>
            <tbody>
              {NODES.map((n) => (
                <tr key={n.id}>
                  <td className="mono">{n.id}</td>
                  <td>{n.kind}</td>
                  <td>{n.operator}</td>
                  <td>{n.uptime}%</td>
                  <td>{n.verified}</td>
                  <td>
                    {n.lagRecords === 0 ? (
                      <span className="status status-ok">
                        <CheckIcon size={14} />
                        In sync
                      </span>
                    ) : (
                      <span className="status status-quiet">
                        <ClockIcon size={14} />
                        {n.lagRecords} behind
                      </span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
      <p className="small">Run a mirror with one command once the node package is published.</p>
    </main>
  );
}
