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

/** Numeric questions from a schema, in the schema's own order. Non-numeric facts are not asked here yet. */
export function schemaFields(schema: FactSchema | undefined): FactField[] {
  const props = schema?.properties ?? {};
  const required = new Set(schema?.required ?? []);
  return Object.entries(props)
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
