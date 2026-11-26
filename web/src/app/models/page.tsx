// Model chain of custody and inference receipts. Sample data.
import { MODELS } from "@/lib/demo-data";
import { ClockIcon, InfoIcon } from "@/components/icons";

export default function ModelsPage() {
  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Models</h1>
        <p className="support">Which model read an application, where it came from, and every change since. Sample data.</p>
      </div>

      {MODELS.map((m) => (
        <section key={m.digest} className="panel stack-12">
          <div className="panel-head" style={{ marginBottom: 0 }}>
            <h2 className="section-heading">{m.name}</h2>
            <span className="caption">v{m.version}</span>
          </div>
          <div>
            <p className="caption">Digest</p>
            <p className="mono">{m.digest}</p>
          </div>
          <div>
            <p className="caption">Base</p>
            <p className="small">{m.base}</p>
          </div>
          <div>
            <p className="caption" style={{ marginBottom: 4 }}>
              History
            </p>
            <ol className="rows">
              {m.steps.map((s, i) => (
                <li key={s} className="row" style={{ padding: "8px 0" }}>
                  <span className="small">
                    {i + 1}. {s}
                  </span>
                </li>
              ))}
            </ol>
          </div>
          <p className="small num">{m.receipts} inference receipts logged against this digest.</p>
          <p className="status status-quiet">
            <ClockIcon />
            Hardware attestation of the running model is not enabled yet
          </p>
        </section>
      ))}

      <p className="notice">
        <InfoIcon />
        <span>
          Models only read facts from applications. The published rule makes every decision, so a model error can be corrected
          by the applicant before anything is decided.
        </span>
      </p>
    </main>
  );
}
