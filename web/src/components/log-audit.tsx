"use client";

// Checks, in this browser, that what a page shows came from the real log: every record's hash and
// signature, the Merkle root of the whole log against the signed head, and that the log only grew.
// Pages that show figures hand them in, and the browser recomputes them from the verified records.
import { useEffect, useState } from "react";
import type { LogEntry } from "@/lib/demo-data";
import { checkAnchor, latestAnchors, type AnchorCheck } from "@/lib/anchor-check";
import { fairness, modelFigures } from "@/lib/stats";
import { forgetPinnedHead } from "@/lib/verify";
import { mismatches, resetVerifiedLog, verifyWholeLog, type VerifiedLog } from "@/lib/verified-log";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

type Props = {
  /** Entries the page shows; each must match the verified log. */
  shown?: { index: number; leaf_hash: string }[];
  /** Figures the server computed; the browser recomputes them and compares. */
  figures?: { kind: "fairness" | "models"; value: unknown };
  /** Also check the newest anchors against the log and the chain. */
  anchors?: boolean;
};

type Line = { ok: boolean | null; text: string };

const Icon = ({ ok }: { ok: boolean | null }) => (ok === true ? <CheckIcon /> : ok === false ? <BlockIcon /> : <ClockIcon />);
const cls = (ok: boolean | null) => (ok === true ? "status-ok" : ok === false ? "status-error" : "status-quiet");

export function LogAudit({ shown, figures, anchors }: Props) {
  const [lines, setLines] = useState<Line[] | null>(null);
  const [anchorLines, setAnchorLines] = useState<AnchorCheck[]>([]);
  const [stale, setStale] = useState(false);
  const shownKey = JSON.stringify(shown ?? []);

  useEffect(() => {
    let live = true;
    (async () => {
      const v = await verifyWholeLog();
      if (!live) return;
      setLines(describe(v, shown, figures));
      setStale(v.status !== "unavailable" && v.consistency === false);
      if (anchors && v.status !== "unavailable") {
        const checks = await Promise.all(latestAnchors(v).map((a) => checkAnchor(a, v)));
        if (live) setAnchorLines(checks);
      }
    })();
    return () => {
      live = false;
    };
    // The figures are derived from the same log as `shown`, so the shown entries are the trigger.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [shownKey, anchors]);

  return (
    <section className="stack-8" aria-live="polite" aria-label="Verification in this browser">
      {lines === null ? (
        <p className="status status-quiet">
          <span className="spinner" aria-hidden />
          Verifying the log in this browser
        </p>
      ) : (
        lines.map((l, i) => (
          <p key={i} className={`status ${cls(l.ok)}`}>
            <Icon ok={l.ok} />
            {l.text}
          </p>
        ))
      )}
      {anchorLines.map((a) => (
        <AnchorLines key={a.tx} a={a} />
      ))}
      {stale && (
        <button
          className="btn btn-secondary"
          onClick={() => (forgetPinnedHead(), resetVerifiedLog(), setLines(null), location.reload())}
        >
          Forget the remembered log head
        </button>
      )}
    </section>
  );
}

export function AnchorLines({ a }: { a: AnchorCheck }) {
  const simulated = a.chain === "mock";
  return (
    <>
      <p className={`status ${cls(a.prefix)}`}>
        <Icon ok={a.prefix} />
        {a.prefix === true
          ? `Anchor ${a.tx} commits to the first ${a.logSize} records of this log`
          : a.prefix === false
            ? `Anchor ${a.tx} does not match the first ${a.logSize} records of this log`
            : `Anchor ${a.tx} could not be matched against the log`}
      </p>
      <p className={`status ${cls(a.onChain === "unknown" ? null : a.onChain)}`}>
        <Icon ok={a.onChain === "unknown" ? null : a.onChain} />
        {a.onChain === true
          ? `The ${simulated ? "simulated " : ""}${a.chain} chain holds the same root for ${a.tx}${simulated ? "; nothing is recorded outside this machine" : ""}`
          : a.onChain === false
            ? `The ${a.chain} chain holds a different root for ${a.tx}`
            : a.onChain === "unknown"
              ? `The ${a.chain} chain has no record of ${a.tx}${simulated ? " (anchored before the local chain kept a ledger)" : ""}`
              : `The ${a.chain} chain could not be asked about ${a.tx}`}
      </p>
    </>
  );
}

function describe(v: VerifiedLog, shown: Props["shown"], figures: Props["figures"]): Line[] {
  if (v.status === "unavailable") return [{ ok: null, text: v.reason }];
  const out: Line[] = [];
  if (v.status === "verified") {
    out.push({ ok: true, text: `All ${v.head.size} records verified: hashes, signatures and the Merkle root match the log's signed head` });
  } else {
    const n = v.problems.length;
    out.push({
      ok: false,
      text: v.rootOk
        ? `${n} record${n === 1 ? "" : "s"} failed verification (first: #${v.problems[0]?.index}, ${v.problems[0]?.error})`
        : "The records served do not match the log's signed head: do not rely on what is shown",
    });
    return out;
  }
  out.push({
    ok: v.consistency,
    text:
      v.consistency === true
        ? `The log only grew since you last checked (size ${v.pinnedSize} to ${v.head.size})`
        : v.consistency === false
          ? `The log does not extend the head this browser saw at size ${v.pinnedSize}: history was rewritten, or the log was reset`
          : "First visit: this log head is now remembered, so the next check can prove the log only grew",
  });
  if (shown?.length) {
    const bad = mismatches(shown, v);
    out.push({
      ok: bad.length === 0,
      text: bad.length === 0 ? `The ${shown.length} records shown here match the verified log` : `Records ${bad.map((i) => "#" + i).join(", ")} shown here differ from the verified log`,
    });
  }
  if (figures) {
    const mine = figures.kind === "fairness" ? fairness(v.entries as LogEntry[]) : modelFigures(v.entries as LogEntry[]);
    const same = JSON.stringify(mine) === JSON.stringify(figures.value);
    out.push({
      ok: same,
      text: same ? "Every figure on this page matches what this browser recomputed from the verified records" : "The figures on this page differ from what this browser recomputed from the verified records",
    });
  }
  return out;
}
