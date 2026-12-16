// Tracking links a donor chose to keep on this device. The link is the only way back to a gift made without an account, so the thank-you
// screen offers to remember it here (browser storage; it never leaves the device) as well as to copy it or download a receipt.
export type SavedLink = { token: string; program?: string; amount?: string; at: string };

const KEY = "gb_saved_links";

export function readSavedLinks(): SavedLink[] {
  try {
    const raw = localStorage.getItem(KEY);
    const list = raw ? (JSON.parse(raw) as unknown) : [];
    return Array.isArray(list) ? (list.filter((x) => x && typeof x.token === "string") as SavedLink[]) : [];
  } catch {
    return [];
  }
}

/** Returns false when the browser would not store it (private mode, storage full or blocked). */
export function saveLink(link: SavedLink): boolean {
  try {
    const rest = readSavedLinks().filter((l) => l.token !== link.token);
    localStorage.setItem(KEY, JSON.stringify([link, ...rest].slice(0, 50)));
    return true;
  } catch {
    return false;
  }
}

export function forgetLink(token: string): void {
  try {
    localStorage.setItem(KEY, JSON.stringify(readSavedLinks().filter((l) => l.token !== token)));
  } catch {
    /* nothing to forget */
  }
}

/** The plain-text receipt a donor can download. */
export function receiptText(o: { url: string; program?: string; amount?: string; txHash?: string; at?: string }): string {
  const lines = ["Glassbox gift receipt", ""];
  if (o.program) lines.push(`Programme: ${o.program}`);
  if (o.amount) lines.push(`Amount: ${o.amount}`);
  lines.push(`Date: ${o.at ?? new Date().toISOString()}`);
  if (o.txHash) lines.push(`Chain transaction: ${o.txHash}`);
  lines.push("", "Your private tracking link. It shows each decision and payout your gift funds.", "Anyone who has this link can see that page, so keep it to yourself:", o.url, "");
  return lines.join("\n");
}
