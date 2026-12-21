// Model chain of custody and inference receipts, read from model.manifest and inference.receipt log records.
import { BUILTIN_READER_DIGEST } from "@/lib/builtin-reader";
import Link from "next/link";
import { allEntries } from "@/lib/api";
import { modelFigures } from "@/lib/stats";
import { BlockIcon, InfoIcon } from "@/components/icons";
import { LogAudit } from "@/components/log-audit";
import { AttestationCheck } from "@/components/attestation-check";
import { resolveTestRoot } from "@/lib/attest";

export const dynamic = "force-dynamic";

export default async function ModelsPage() {
  const log = await allEntries();
  const manifests = (log ?? []).filter((e) => e.record.type === "model.manifest");
  const receipts = (log ?? []).filter((e) => e.record.type === "inference.receipt");
  const byDigest = new Map<string, { count: number; modes: Set<string> }>();
  for (const r of receipts) {
    const b = r.record.body as Record<string, string>;
    const cur = byDigest.get(b.model_digest) ?? { count: 0, modes: new Set<string>() };
    cur.count++;
    cur.modes.add(b.mode);
    byDigest.set(b.model_digest, cur);
  }
  const root = resolveTestRoot(process.env);
  const receiptsFor = (digest: string) => receipts.filter((r) => r.record.body.model_digest === digest);
  const manifested = new Set(manifests.map((m) => String(m.record.body.model_digest)));
  const unknown = [...byDigest].filter(([d]) => !manifested.has(d));

  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Models</h1>
        <p className="support">Which model read an application, where it came from, and every receipt it has produced.</p>
      </div>

      {log === null && <p className="support">The log is not reachable right now.</p>}
      {root.error && <p className="panel small status-error" role="alert"><BlockIcon />{root.error}</p>}
      {root.pem && (
        <p className="panel small status-error" role="note" data-testid="test-root-banner">
          <BlockIcon />
          This server trusts a TEST attestation root, for development. A document that checks out below was made by a synthetic enclave, not by AWS, and proves nothing about real hardware.
        </p>
      )}
      {log && manifests.length === 0 && (
        <p className="panel small">
          No model manifest has been published. Create one with <span className="mono">glassbox-provenance manifest</span>, sign
          it, then <span className="mono">publish</span> it to the log.
        </p>
      )}

      {manifests.map((m) => {
        const b = m.record.body as Record<string, string | number | null>;
        const used = byDigest.get(String(b.model_digest));
        return (
          <section key={m.index} className="panel stack-12">
            <div className="panel-head" style={{ marginBottom: 0 }}>
              <h2 className="section-heading">{String(b.model)}</h2>
              <Link href={`/explorer/${m.index}`} className="text-action">Record #{m.index}</Link>
            </div>
            <div><p className="caption">Digest</p><p className="mono">{String(b.model_digest)}</p></div>
            <div><p className="caption">Source</p><p className="small">{String(b.source)}, licence {String(b.license)}</p></div>
            <div><p className="caption">Parent</p><p className="small">{b.parent ? String(b.parent) : "none (a base model)"}{Number(b.changes) ? `, ${b.changes} recorded change(s)` : ""}</p></div>
            <p className="small num">{used?.count ?? 0} inference receipts logged against this digest.</p>
            <div><p className="caption">Hardware attestation</p>
              {root.error ? <p className="small">Not shown (see the notice above).</p> : (
                <AttestationCheck receipts={receiptsFor(String(b.model_digest))} manifests={manifests} testRootPem={root.pem} />
              )}
            </div>
          </section>
        );
      })}

      {unknown.map(([digest, u]) => (
        <section key={digest} className="panel stack-8">
          <h2 className="section-heading">
            {digest === BUILTIN_READER_DIGEST ? "Built-in message reader (rules, not a model)" : digest === `sha256:${"0".repeat(64)}` ? "Unrecorded model" : "Model with no manifest on the log"}
          </h2>
          <p className="mono">{digest}</p>
          {digest === BUILTIN_READER_DIGEST ? (
            <p className="small num">
              {u.count} receipt(s), mode {[...u.modes].join(", ")}. This is the reader behind the Apply page: a fixed set of rules in the open source code that finds numbers such as
              &quot;two months behind&quot; in what an applicant writes. It has no model weights, so there is nothing to put in a manifest, and the applicant&apos;s words are read on the
              charity&apos;s own server and never sent anywhere. Each receipt holds hashes only, never the text. The applicant checks every number it finds before anything is decided.
            </p>
          ) : (
            <p className="small num">{u.count} receipt(s), mode {[...u.modes].join(", ")}. Nobody has published a manifest for this digest, so its origin cannot be checked.</p>
          )}
          {!root.error && [...u.modes].some((m) => m === "aws-nitro") && (
            <AttestationCheck receipts={receiptsFor(digest)} manifests={manifests} testRootPem={root.pem} />
          )}
        </section>
      ))}

      <p className="notice">
        <InfoIcon />
        <span>
          Models only read facts from applications. The published rule makes every decision, so a model error can be corrected
          by the applicant before anything is decided. Receipts marked unattested prove which model and code were named, not that the hardware ran them; only an aws-nitro receipt that verifies above says more, and only about the enclave image its manifest allows.
        </span>
      </p>

      <div className="panel">
        <LogAudit figures={{ kind: "models", value: modelFigures(log ?? []) }} />
      </div>
    </main>
  );
}
