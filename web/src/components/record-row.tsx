import Link from "next/link";
import type { LogEntry } from "@/lib/demo-data";
import { describeRecord } from "@/lib/records";
import { formatTs } from "@/lib/format";
import { BlockIcon, ChevronDownIcon } from "./icons";

/** One log record as an expandable row. Shows the plain-language summary first, the signed envelope on demand. */
export function RecordRow({ entry }: { entry: LogEntry }) {
  const d = describeRecord(entry.record);
  return (
    <li>
      <details>
        <summary className="row">
          <span className="row-main">
            <span className="row-title" style={{ display: "block" }}>
              {d.title}
            </span>
            <span className="small" style={{ display: "block" }}>
              {d.detail}
            </span>
            <span className="caption num" style={{ display: "block" }}>
              #{entry.index} / {entry.record.type} / {formatTs(entry.record.ts)}
            </span>
          </span>
          <span style={{ display: "flex", alignItems: "center", gap: 8 }}>
            {d.blocked ? (
              <span className="status status-error">
                <BlockIcon />
                Blocked
              </span>
            ) : d.amount ? (
              <span className="row-value">{d.amount}</span>
            ) : null}
            <span className="status-quiet" style={{ display: "inline-flex" }}>
              <ChevronDownIcon />
            </span>
          </span>
        </summary>
        <div className="stack-8" style={{ paddingBottom: 14 }}>
          <p className="caption">Leaf hash</p>
          <p className="mono">{entry.leaf_hash}</p>
          <pre className="code">{JSON.stringify(entry.record, null, 2)}</pre>
          <Link href={`/explorer/${entry.index}`} className="text-action">
            Open record and verify
          </Link>
        </div>
      </details>
    </li>
  );
}
