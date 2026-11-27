"use client";

// Per model, whether its receipts are hardware-attested, checked in this browser: the attestation
// document is fetched by its hash, verified by the WASM verifier against the policy in the model's
// manifest on the log, and the result is written out in plain words. Nothing here is taken on trust
// from the server: it only supplies bytes whose hash the receipt names.
import { useEffect, useState } from "react";
import type { LogEntry } from "@/lib/demo-data";
import { API_BASE } from "@/lib/api";
import { checkReceipt, loadAttest, shortHash, tally, type Check } from "@/lib/attest";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

type Props = {
  /** The receipts for one model digest, and every model.manifest entry on the log. */
  receipts: LogEntry[];
  manifests: LogEntry[];
  /** A TEST root's PEM, only when the server was configured with one outside production. */
  testRootPem?: string;
};

const MAX_SHOWN = 20;

const Icon = ({ s }: { s: Check["state"] }) => (s === "verified" ? <CheckIcon /> : s === "failed" ? <BlockIcon /> : <ClockIcon />);
const cls = (s: Check["state"]) => (s === "verified" ? "status-ok" : s === "failed" ? "status-error" : "status-quiet");

export function AttestationCheck({ receipts, manifests, testRootPem }: Props) {
  const [checks, setChecks] = useState<Check[] | null>(null);
  const shown = receipts.slice(-MAX_SHOWN).reverse();

  useEffect(() => {
    let live = true;
    (async () => {
      const mod = await loadAttest();
      const out: Check[] = [];
      for (const r of shown) {
        out.push(
          mod
            ? await checkReceipt(r, manifests, {
                verify: (j) => mod.verifyAttestation(j),
                testRootPem,
                fetchDoc: async (ref) => {
                  const res = await fetch(API_BASE + ref);
                  return res.ok ? new Uint8Array(await res.arrayBuffer()) : null;
                },
              })
            : { state: "unchecked", text: "Could not check: the attestation verifier did not load in this browser." },
        );
      }
      if (live) setChecks(out);
    })();
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [JSON.stringify(shown.map((r) => r.leaf_hash)), JSON.stringify(manifests.map((m) => m.leaf_hash)), testRootPem]);

  if (receipts.length === 0) return <p className="status status-quiet" data-testid="attest-summary"><ClockIcon />No receipts yet, so nothing to attest.</p>;
  if (!checks) return <p className="status status-quiet" data-testid="attest-summary"><ClockIcon />Checking attestation in this browser…</p>;

  const t = tally(checks);
  const worst: Check["state"] = t.failed ? "failed" : t.verified && !t.unattested && !t.unchecked ? "verified" : t.verified ? "verified" : t.unchecked ? "unchecked" : "unattested";
  const parts = [
    t.verified && `${t.verified} hardware-attested and verified`,
    t.failed && `${t.failed} failed verification`,
    t.unattested && `${t.unattested} not attested`,
    t.unchecked && `${t.unchecked} could not be checked`,
  ].filter(Boolean);

  return (
    <div className="stack-8" data-testid="attest-panel">
      <p className={`status ${cls(worst)}`} data-testid="attest-summary">
        <Icon s={worst} />
        {parts.join(", ")}
        {receipts.length > shown.length ? ` (newest ${shown.length} of ${receipts.length} receipts checked)` : ""}
      </p>
      <ul className="stack-8" style={{ listStyle: "none", padding: 0, margin: 0 }}>
        {shown.map((r, i) => {
          const c = checks[i];
          return (
            <li key={r.index} className={`status ${cls(c.state)}`} data-testid="attest-receipt" data-state={c.state}>
              <Icon s={c.state} />
              <span>
                <span className="mono">Receipt #{r.index}</span>: {c.text}
                {c.state === "verified" && (
                  <span className="small" style={{ display: "block" }}>
                    Enclave image measurement (PCR0) <span className="mono">{shortHash(c.detail.pcr0)}</span>
                    {c.detail.policyChecked
                      ? `, matches the published manifest (record #${c.detail.manifestIndex}).`
                      : ", not compared with a manifest."}{" "}
                    Document made {c.detail.documentTime}, module <span className="mono">{c.detail.moduleId}</span>.
                  </span>
                )}
              </span>
            </li>
          );
        })}
      </ul>
    </div>
  );
}
