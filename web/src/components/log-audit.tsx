"use client";

// Checks, in this browser, that what a page shows came from the real log: every record's hash and
// signature, the Merkle root of the whole log against the signed head, and that the log only grew.
// Pages that show figures hand them in, and the browser recomputes them from the verified records.
import { useEffect, useState } from "react";
import type { LogEntry } from "@/lib/demo-data";
import { checkAnchor, newestAnchors, type AnchorCheck } from "@/lib/anchor-check";
import { fairness, modelFigures, treasuryDifferences, treasuryFromLog } from "@/lib/stats";
import { forgetPinnedHead } from "@/lib/verify";
import { checkShown, forgetFrontier, resetVerifiedLog, verifyWholeLog, type Verified, type VerifiedLog } from "@/lib/verified-log";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

type Treasury = { donated: number; paid_out: number; programs: { id: string; donated: number; paid_out?: number }[] };
export type Figures = { kind: "fairness" | "models"; value: unknown } | { kind: "treasury"; value: Treasury };

type Props = {
  /** Entries the page shows: each must hash and verify as given and be in the verified log. */
  shown?: LogEntry[];
  /** Figures the server computed; the browser recomputes them and compares. */
  figures?: Figures;
  /** Anchor records to check against the log and against the chain (the newest few are used). */
  anchors?: LogEntry[];
};

type Line = { ok: boolean | null; text: string };

const Icon = ({ ok }: { ok: boolean | null }) => (ok === true ? <CheckIcon /> : ok === false ? <BlockIcon /> : <ClockIcon />);
const cls = (ok: boolean | null) => (ok === true ? "status-ok" : ok === false ? "status-error" : "status-quiet");

/** Past this many shown records a fresh full pass is cheaper than a proof for each one. */
const RESUME_MAX_SHOWN = 30;

export function LogAudit({ shown, figures, anchors }: Props) {
  const [lines, setLines] = useState<Line[] | null>(null);
  const [anchorLines, setAnchorLines] = useState<AnchorCheck[]>([]);
  const [stale, setStale] = useState(false);
  const key = JSON.stringify([(shown ?? []).map((e) => e.leaf_hash), (anchors ?? []).map((e) => e.leaf_hash), !!figures]);

  useEffect(() => {
    let live = true;
    (async () => {
      const v = await verifyWholeLog({ needAll: !!figures || (shown?.length ?? 0) > RESUME_MAX_SHOWN });
      if (!live) return;
      const out = await describe(v, shown, figures);
      if (!live) return;
      setLines(out);
      setStale(v.status !== "unavailable" && v.consistency === false);
      if (anchors?.length && v.status !== "unavailable") {
        const checks = await Promise.all(newestAnchors(anchors).map((a) => checkAnchor(a, v)));
        if (live) setAnchorLines(checks);
      }
    })();
    return () => {
      live = false;
    };
    // `key` covers everything that should re-run the audit.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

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
      {stale && <ForgetHead />}
    </section>
  );
}

export function ForgetHead({ onForget }: { onForget?: () => void }) {
  return (
    <button
      className="btn btn-secondary"
      onClick={() => {
        forgetPinnedHead();
        forgetFrontier();
        resetVerifiedLog();
        if (onForget) onForget();
        else location.reload();
      }}
    >
      Forget the remembered log head
    </button>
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

/** The lines that say whether the log itself verified and how it relates to what this browser saw. */
export function logLines(v: Verified): Line[] {
  if (v.status !== "verified") {
    const n = v.problems.length;
    return [
      {
        ok: false,
        text: v.rootOk
          ? `${n} record${n === 1 ? "" : "s"} failed verification (first: #${v.problems[0]?.index}, ${v.problems[0]?.error})`
          : "The records served do not match the log's signed head: do not rely on what is shown",
      },
    ];
  }
  const out: Line[] = [
    {
      ok: true,
      text: !v.resumed
        ? `All ${v.head.size} records verified: hashes, signatures and the Merkle root match the log's signed head`
        : v.head.size === v.pinnedSize
          ? `The log is unchanged since you last verified it (${v.head.size} records) and still matches the signed head`
          : `The ${v.head.size - (v.pinnedSize ?? 0)} new records verified, and the whole log still matches the signed head`,
    },
  ];
  out.push({
    ok: v.consistency,
    text:
      v.consistency === true
        ? `The log only grew since you last checked (size ${v.pinnedSize} to ${v.head.size})`
        : v.consistency === false
          ? `The log does not extend the head this browser saw at size ${v.pinnedSize}: history was rewritten, or the log was reset`
          : "First visit: this log head is now remembered, so the next check can prove the log only grew",
  });
  return out;
}

async function describe(v: VerifiedLog, shown: Props["shown"], figures: Props["figures"]): Promise<Line[]> {
  if (v.status === "unavailable") return [{ ok: null, text: v.reason }];
  const out = logLines(v);
  if (v.status !== "verified") return out;
  if (shown?.length) {
    const bad = await checkShown(shown, v);
    out.push({
      ok: bad.length === 0,
      text:
        bad.length === 0
          ? `The ${shown.length} records shown here match the verified log`
          : `${bad.length} record${bad.length === 1 ? "" : "s"} shown here ${bad.length === 1 ? "does" : "do"} not match the verified log (${bad
              .slice(0, 3)
              .map((b) => `#${b.index}: ${b.reason}`)
              .join("; ")})`,
    });
  }
  if (figures) {
    if (!v.complete) {
      out.push({ ok: null, text: "Figures not recomputed: the log is too large to hold in this browser" });
    } else {
      let same: boolean;
      if (figures.kind === "treasury") same = treasuryDifferences(figures.value, treasuryFromLog(v.entries)).length === 0;
      else {
        const mine = figures.kind === "fairness" ? fairness(v.entries) : modelFigures(v.entries);
        same = JSON.stringify(mine) === JSON.stringify(figures.value);
      }
      out.push({
        ok: same,
        text: same
          ? "Every figure on this page matches what this browser recomputed from the verified records"
          : "The figures on this page differ from what this browser recomputed from the verified records",
      });
    }
  }
  return out;
}
