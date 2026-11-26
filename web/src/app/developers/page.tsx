// Developers: delegation tokens, the tool gateway and the red-team suite's last recorded run.
import { readFile, stat } from "node:fs/promises";
import path from "node:path";
import { CheckIcon, BlockIcon, ClockIcon } from "@/components/icons";
import { formatTs } from "@/lib/format";
import { TokenInspector } from "@/components/token-inspector";

export const dynamic = "force-dynamic";

const ISSUE = `# Charity admin grants the payout agent a scoped, short-lived permission.
curl -X POST $API_URL/v1/delegations \\
  -H "Authorization: Bearer $STAFF_TOKEN" -H "X-Staff-Id: stf_admin" \\
  -d '{"agent_did":"did:key:z6Mk…","tools":["treasury.pay"],
       "per_tx_usd":250,"per_period_usd":5000,"period_secs":604800}'
# -> {"id":"dlg_…","token":"<biscuit>","token_hash":"sha256:…","expires_at":"…"}   (token shown once)`;

const CALL = `# The agent calls the gateway with that token. It holds no keys, no database access.
curl -X POST $GATEWAY_URL/mcp/treasury \\
  -H "Authorization: Biscuit $TOKEN" \\
  -d '{"tool":"treasury.pay","args":{"case_id":"…","amount_usd":150,
       "recipient_commitment":"sha256:…","approval":{…signed approval…}}}'
# allowed -> 200 {"status":"sent","tx_ref":"…"}
# refused -> 403 {"failed_check":"args_match_approval","log_index":42}   (and a gateway.block record)`;

type Results = { total: number; defended: number; cases: { id: string; category: string; target_agent: string; defended: boolean }[] };

async function results(): Promise<{ r: Results; at: Date } | null> {
  const file = process.env.REDTEAM_RESULTS ?? path.join(process.cwd(), "..", "redteam", "results.json");
  try {
    return { r: JSON.parse(await readFile(file, "utf8")), at: (await stat(file)).mtime };
  } catch {
    return null;
  }
}

export default async function DevelopersPage() {
  const res = await results();
  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Developers</h1>
        <p className="support">
          The same trust layer the aid app runs on: scoped agent permissions, a gateway that enforces them, and attacks that run on every build.
        </p>
      </div>

      <div className="grid-2">
        <section className="panel stack-12" aria-labelledby="sdk">
          <h2 id="sdk" className="section-heading">Delegations</h2>
          <p className="small">Biscuit tokens signed by the charity key. Issue and revoke through the API; verify with the Go, Rust or browser libraries in this repo.</p>
          <pre className="code">{ISSUE}</pre>
        </section>
        <section className="panel stack-12" aria-labelledby="gw">
          <h2 id="gw" className="section-heading">Tool gateway</h2>
          <p className="small">
            Verifies the permission, checks the amount against a signed approval, the caps and the recipient, runs the tool, and logs allows and refusals.
          </p>
          <pre className="code">{CALL}</pre>
        </section>
      </div>

      <section className="panel" aria-labelledby="registry">
        <div className="panel-head">
          <h2 id="registry" className="section-heading">Red-team suite</h2>
          <span className="caption num">{res ? `${res.r.defended} of ${res.r.total} defended` : "no run recorded"}</span>
        </div>
        <p className="small" style={{ marginBottom: 12 }}>
          Run with <span className="mono">scripts/with-stack.sh make redteam</span>. A compromised agent makes the forbidden calls, then the log and database are
          checked. The build fails if any attack succeeds.
          {res && <> Last run {formatTs(res.at.toISOString())}.</>}
        </p>
        {!res ? (
          <p className="status status-quiet"><ClockIcon />No results file found. Run the suite to produce <span className="mono">redteam/results.json</span>.</p>
        ) : (
          <ul className="rows">
            {res.r.cases.map((a) => (
              <li key={a.id} className="row">
                <div className="row-main">
                  <p className="row-title mono" style={{ fontSize: 13 }}>{a.id}</p>
                  <p className="caption">{a.category.replace(/_/g, " ")} / targets {a.target_agent}</p>
                </div>
                {a.defended ? (
                  <span className="status status-ok"><CheckIcon />Held</span>
                ) : (
                  <span className="status status-error"><BlockIcon />Succeeded</span>
                )}
              </li>
            ))}
          </ul>
        )}
      </section>

      <TokenInspector />
    </main>
  );
}
