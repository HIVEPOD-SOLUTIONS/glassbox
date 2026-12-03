/**
 * Reads what the multisig contract answers, defensively: the dashboard shows a multisig it did not write
 * the contract for, so an answer of an unexpected shape is shown as "unknown", never as a made-up number.
 * (cw3 shapes: threshold {absolute_count:{weight,total_weight}}, voters {voters:[{addr,weight}]},
 * proposals {proposals:[{id,title,status,...}]}.)
 */
export type Voter = { addr: string; weight: number };
export type Proposal = { id: number; title: string; status: string };

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);

export function votersOf(raw: unknown): Voter[] {
  const list = isObj(raw) && Array.isArray(raw.voters) ? raw.voters : [];
  return list.flatMap((v) => (isObj(v) && typeof v.addr === "string" && typeof v.weight === "number" ? [{ addr: v.addr, weight: v.weight }] : []));
}

export function proposalsOf(raw: unknown): Proposal[] {
  const list = isObj(raw) && Array.isArray(raw.proposals) ? raw.proposals : [];
  return list.flatMap((p) =>
    isObj(p) && typeof p.id === "number" ? [{ id: p.id, title: typeof p.title === "string" ? p.title : "(untitled)", status: typeof p.status === "string" ? p.status : "unknown" }] : [],
  );
}

/** "2 of 3" for an absolute-count threshold; "unknown" for any other shape, never a guess. */
export function describeThreshold(raw: unknown): string {
  if (isObj(raw) && isObj(raw.absolute_count)) {
    const { weight, total_weight } = raw.absolute_count;
    if (typeof weight === "number" && typeof total_weight === "number") return `${weight} of ${total_weight}`;
  }
  return "unknown";
}

/** Short label for an address in a list: the first and last characters, never an invented name. */
export function shortAddr(a: string): string {
  return a.length > 20 ? `${a.slice(0, 10)}…${a.slice(-6)}` : a;
}

/**
 * The command a member runs for one proposal, with its id filled in (the same commands the request builder prints for a new one). An open
 * proposal is voted on; one that has passed is executed by anyone; a finished or rejected one needs nothing. Nothing here sends anything:
 * a member's key stays on their own machine.
 */
export function proposalCommands(contract: string, p: Proposal): { vote?: string; execute?: string } {
  if (!Number.isInteger(p.id) || p.id < 0 || !contract) return {};
  if (p.status === "open") return { vote: `chainctl multisig vote --contract ${contract} --proposal ${p.id} --vote yes --yes` };
  if (p.status === "passed") return { execute: `chainctl multisig execute --contract ${contract} --proposal ${p.id} --yes` };
  return {};
}
