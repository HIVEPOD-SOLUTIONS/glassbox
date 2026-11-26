// Single record: plain-language summary, the signed envelope, and an in-browser hash check.
import Link from "next/link";
import { notFound } from "next/navigation";
import { getEntry, recentEntries } from "@/lib/api";
import { describeRecord } from "@/lib/records";
import { formatTs } from "@/lib/format";
import { RecordVerify } from "./verify";

export const dynamic = "force-dynamic";

export default async function RecordPage({ params }: { params: Promise<{ index: string }> }) {
  const { index } = await params;
  const entry = Number.isInteger(Number(index)) ? await getEntry(Number(index)) : null;
  if (!entry) notFound();
  const anchors = (await recentEntries(500, "checkpoint.anchor"))?.entries ?? [];
  const anchor = [...anchors].reverse().find((a) => Number(a.record.body.log_size) > entry.index) ?? null;
  const d = describeRecord(entry.record);

  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <Link href="/explorer" className="text-action">
        Back to ledger
      </Link>
      <div className="stack-8">
        <h1 className="page-heading">{d.title}</h1>
        <p className="support">{d.detail}</p>
        <p className="caption num">
          Record #{entry.index} / {entry.record.type} / {formatTs(entry.record.ts)}
        </p>
      </div>

      <section className="panel stack-12">
        <div>
          <p className="caption">Subject</p>
          <p className="mono">{entry.record.subject}</p>
        </div>
        <div>
          <p className="caption">Signed by</p>
          <p className="mono">{entry.record.signer}</p>
        </div>
        <div>
          <p className="caption">Anchored on {String(anchor?.record.body.chain ?? "no chain yet")}</p>
          <p className="mono">{String(anchor?.record.body.tx_hash ?? "Not yet anchored")}</p>
        </div>
        <div>
          <p className="caption">Leaf hash</p>
          <p className="mono">{entry.leaf_hash}</p>
        </div>
      </section>

      <section className="panel stack-12">
        <h2 className="section-heading">Signed record</h2>
        <pre className="code">{JSON.stringify(entry.record, null, 2)}</pre>
      </section>

      <RecordVerify entry={entry} />
    </main>
  );
}
