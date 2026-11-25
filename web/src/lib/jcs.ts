/**
 * RFC 8785 JSON Canonicalization (subset sufficient for Glassbox records:
 * objects, arrays, strings, finite numbers, booleans, null).
 * Keys sorted by UTF-16 code units; numbers use ECMAScript serialisation.
 */
export function jcs(value: unknown): string {
  if (value === null || typeof value !== "object") {
    if (typeof value === "number" && !Number.isFinite(value)) throw new Error("non-finite number");
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) return `[${value.map(jcs).join(",")}]`;
  const obj = value as Record<string, unknown>;
  return `{${Object.keys(obj)
    .filter((k) => obj[k] !== undefined)
    .sort()
    .map((k) => `${JSON.stringify(k)}:${jcs(obj[k])}`)
    .join(",")}}`;
}

/** leaf_hash = SHA-256(0x00 || JCS(envelope)), RFC 6962 leaf prefix. Runs in the browser via WebCrypto. */
export async function leafHash(envelope: unknown): Promise<string> {
  const body = new TextEncoder().encode(jcs(envelope));
  const buf = new Uint8Array(body.length + 1);
  buf[0] = 0x00;
  buf.set(body, 1);
  const digest = await crypto.subtle.digest("SHA-256", buf);
  const hex = Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("");
  return `sha256:${hex}`;
}
