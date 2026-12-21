/**
 * Turns a programme's fact schema into the questions a form asks, and carries answers from the
 * Find help page to the Apply page inside this browser tab only (sessionStorage, never the server).
 */
import type { FactSchema, Program, PublishedRule } from "./api";
import { factsUsed, parseCel } from "./cel-lite";

export type FactField = { key: string; label: string; hint: string; integer: boolean; min?: number; max?: number; required: boolean };

/** "monthly_income_usd" -> "Monthly income usd": a readable fallback when a schema has no title. */
export function humanize(key: string): string {
  const s = key.replace(/_/g, " ").trim();
  return s.charAt(0).toUpperCase() + s.slice(1);
}

/**
 * Numeric questions from a schema, in the order its `required` list gives them (the API sends `properties` as a map,
 * which arrives sorted by key), then any optional ones. Non-numeric facts are not asked here yet.
 */
export function schemaFields(schema: FactSchema | undefined): FactField[] {
  const props = schema?.properties ?? {};
  const order = schema?.required ?? [];
  const required = new Set(order);
  const rank = (k: string) => (required.has(k) ? order.indexOf(k) : order.length);
  return Object.entries(props)
    .sort(([a], [b]) => rank(a) - rank(b))
    .filter(([, p]) => p.type === "number" || p.type === "integer")
    .map(([key, p]) => ({
      key,
      label: p.title ?? humanize(key),
      hint: p.description ?? "",
      integer: p.type === "integer",
      min: p.minimum,
      max: p.maximum,
      required: required.has(key),
    }));
}

/** Fields for a programme: from its schema, or (older API) from the facts its rule reads. */
export function programFields(program: Program, rule: PublishedRule | null): FactField[] {
  const fromSchema = schemaFields(program.facts_schema);
  if (fromSchema.length || !rule) return fromSchema;
  try {
    const keys = [...factsUsed(parseCel(rule.rule.eligible)), ...factsUsed(parseCel(rule.rule.amount))];
    return keys
      .filter((k, i) => keys.indexOf(k) === i)
      .map((key) => ({ key, label: humanize(key), hint: "", integer: false, required: true }));
  } catch {
    return [];
  }
}

/** The rule deciding a programme today. */
export function ruleFor(program: Program, rules: PublishedRule[] | null): PublishedRule | null {
  if (!rules) return null;
  return (
    rules.find((r) => `${r.rule_id}@${r.version}` === program.rule) ??
    rules.find((r) => r.rule_id === program.id && r.in_effect) ??
    null
  );
}

/** Checks one typed answer. Returns an error to show, the number, or undefined when left blank. */
export function readAnswer(f: FactField, raw: string): { error?: string; value?: number } {
  const s = raw.trim();
  if (s === "") return {};
  const n = Number(s);
  if (!Number.isFinite(n)) return { error: "Enter a number" };
  if (f.min !== undefined && n < f.min) return { error: `Must be ${f.min} or more` };
  if (f.max !== undefined && n > f.max) return { error: `Must be ${f.max} or less` };
  if (f.integer && !Number.isInteger(n)) return { error: "Enter a whole number" };
  return { value: n };
}

/** The facts the message reader knows how to read (the rent programme's). */
export const READER_FACT_KEYS = ["monthly_income_usd", "arrears_months", "arrears_usd", "household_size"] as const;

/**
 * Whether the message reader can help with a programme: only when the programme asks for at least one of the facts it reads. A different programme (a
 * savings loan, say) asks for other facts, so the reader is not called and the applicant fills the form in as before.
 */
export function readerFits(fields: FactField[]): boolean {
  return fields.some((f) => (READER_FACT_KEYS as readonly string[]).includes(f.key));
}

/**
 * Puts the numbers a reader found into the fields the page shows. Anything the applicant has already typed stays as it is,
 * and keys that are not one of the page's fields are dropped, so a reader can never add a fact the programme does not ask for.
 */
export function applySuggestions(
  current: Record<string, string>,
  facts: Record<string, number>,
  fields: FactField[],
  /**
   * An earlier reading of different words, when there was one. A number that came from it and is still exactly as it was read has not been touched by the
   * applicant, so it is cleared and read again; one they edited, or typed themselves, is kept.
   */
  previous?: { facts: Record<string, number> | null; keys: string[] },
): { values: Record<string, string>; suggested: string[] } {
  const values = { ...current };
  const suggested: string[] = [];
  const kept: string[] = [];
  for (const k of previous?.keys ?? []) {
    const was = previous?.facts?.[k];
    if (typeof was === "number" && values[k] === String(was)) values[k] = "";
    else if ((values[k] ?? "").trim() !== "") kept.push(k); // edited by the applicant: still theirs, and still marked as started from the message
  }
  for (const f of fields) {
    const n = Object.prototype.hasOwnProperty.call(facts, f.key) ? facts[f.key] : undefined;
    if (typeof n !== "number" || !Number.isFinite(n)) continue;
    if ((values[f.key] ?? "").trim() !== "") continue;
    values[f.key] = String(n);
    suggested.push(f.key);
  }
  return { values, suggested: [...suggested, ...kept.filter((k) => !suggested.includes(k))] };
}

const PREFILL_KEY = "glassbox.findhelp.answers";

export function savePrefill(answers: Record<string, string>) {
  try {
    sessionStorage.setItem(PREFILL_KEY, JSON.stringify(answers));
  } catch {
    // private browsing or storage blocked: the Apply page just starts empty
  }
}

export function loadPrefill(): Record<string, string> {
  try {
    const v = JSON.parse(sessionStorage.getItem(PREFILL_KEY) ?? "{}");
    if (!v || typeof v !== "object") return {};
    return Object.fromEntries(Object.entries(v).filter(([, x]) => typeof x === "string")) as Record<string, string>;
  } catch {
    return {};
  }
}

export function clearPrefill() {
  try {
    sessionStorage.removeItem(PREFILL_KEY);
  } catch {}
}
