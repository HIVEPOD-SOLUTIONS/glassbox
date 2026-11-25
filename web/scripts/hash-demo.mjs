// Fills leaf_hash in src/lib/demo-records.json: SHA-256(0x00 || JCS(record)).
// Run: node scripts/hash-demo.mjs   (same algorithm as src/lib/jcs.ts)
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const file = fileURLToPath(new URL("../src/lib/demo-records.json", import.meta.url));

function jcs(v) {
  if (v === null || typeof v !== "object") return JSON.stringify(v);
  if (Array.isArray(v)) return `[${v.map(jcs).join(",")}]`;
  return `{${Object.keys(v)
    .filter((k) => v[k] !== undefined)
    .sort()
    .map((k) => `${JSON.stringify(k)}:${jcs(v[k])}`)
    .join(",")}}`;
}

const entries = JSON.parse(readFileSync(file, "utf8"));
for (const e of entries) {
  const h = createHash("sha256");
  h.update(Buffer.from([0x00]));
  h.update(Buffer.from(jcs(e.record), "utf8"));
  e.leaf_hash = `sha256:${h.digest("hex")}`;
}
writeFileSync(file, JSON.stringify(entries, null, 2) + "\n");
console.log(`hashed ${entries.length} records`);
