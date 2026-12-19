const usd = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });

export function formatUsd(n: number): string {
  return usd.format(n);
}

/** Split "$12,480.00" into "$12,480" and ".00" so the fraction can be set smaller. */
export function splitUsd(n: number): { whole: string; fraction: string } {
  const s = usd.format(n);
  const i = s.lastIndexOf(".");
  return i === -1 ? { whole: s, fraction: "" } : { whole: s.slice(0, i), fraction: s.slice(i) };
}

const ts = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

export function formatTs(iso: string): string {
  return `${ts.format(new Date(iso))} UTC`;
}

export function shortHash(h: string, n = 10): string {
  const [algo, hex] = h.includes(":") ? h.split(":", 2) : ["", h];
  const body = hex.length > n * 2 ? `${hex.slice(0, n)}…${hex.slice(-4)}` : hex;
  return algo ? `${algo}:${body}` : body;
}

/** A file size people can read: "820 KB", "2.4 MB". */
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}
