// Developers: delegation SDK, tool gateway and the shared red-team registry.
import { RED_TEAM } from "@/lib/demo-data";
import { CheckIcon } from "@/components/icons";

const SDK = `import { issueDelegation, attenuate } from "@glassbox/sdk";

// Charity root grants the payout agent a scoped permission.
const token = await issueDelegation({
  agent: "did:key:z6MkDemoPayoutAgent",
  tools: ["treasury.pay"],
  caps: { perTxUsd: 250, perPeriodUsd: 5000, periodSecs: 604800 },
  expiresIn: "24h",
});

// An agent can only narrow what it holds, never widen it.
const narrower = attenuate(token, { perTxUsd: 100 });`;

const GATEWAY = `# services/gateway/tools/treasury.pay.yaml (excerpt)
# Every tool call is checked against the signed approval before it runs.
# A failed check returns a refusal and writes a gateway.block record.`;

export default function DevelopersPage() {
  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Developers</h1>
        <p className="support">
          The same trust layer the aid app runs on: scoped agent permissions, a gateway that enforces them, and attacks that
          run on every build.
        </p>
      </div>

      <div className="grid-2">
        <section className="panel stack-12" aria-labelledby="sdk">
          <h2 id="sdk" className="section-heading">
            Delegation SDK
          </h2>
          <p className="small">Issue, narrow, verify and revoke signed permissions. Example, not yet published to npm.</p>
          <pre className="code">{SDK}</pre>
        </section>
        <section className="panel stack-12" aria-labelledby="gw">
          <h2 id="gw" className="section-heading">
            Tool gateway
          </h2>
          <p className="small">
            A drop-in proxy in front of MCP servers. It verifies the permission, checks caps and recipients, runs the tool in a
            sandbox, and logs allows and refusals.
          </p>
          <pre className="code">{GATEWAY}</pre>
        </section>
      </div>

      <section className="panel" aria-labelledby="registry">
        <div className="panel-head">
          <h2 id="registry" className="section-heading">
            Red-team registry
          </h2>
          <span className="caption num">{RED_TEAM.length} attacks</span>
        </div>
        <p className="small" style={{ marginBottom: 12 }}>
          Run with <span className="mono">make redteam</span>. The build fails if any attack succeeds. Results below are the
          sample corpus in <span className="mono">redteam/attacks</span>, not a live run.
        </p>
        <ul className="rows">
          {RED_TEAM.map((a) => (
            <li key={a.id} className="row">
              <div className="row-main">
                <p className="row-title mono" style={{ fontSize: 13 }}>
                  {a.id}
                </p>
                <p className="small">{a.summary}</p>
                <p className="caption">
                  {a.category} / targets {a.target}
                </p>
              </div>
              <span className="status status-ok">
                <CheckIcon />
                {a.status}
              </span>
            </li>
          ))}
        </ul>
      </section>
    </main>
  );
}
