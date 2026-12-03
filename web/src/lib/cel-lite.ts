import { roundCents } from "./round-cents";
/**
 * A small, safe evaluator for the subset of CEL that Glassbox eligibility rules use, so a person can
 * see which programmes are likely to fit them without sending their answers anywhere.
 *
 * Supported: number and boolean literals, `facts.<name>`, parentheses, `!` and unary `-`,
 * `* / % + -`, `< <= > >= == !=`, `&&`, `||` and `cond ? a : b`.
 * Anything else (functions, macros, strings, lists, other variables) throws CelUnsupported, and the
 * caller must say it cannot check that programme here. No eval, no property access beyond the facts
 * object's own keys.
 *
 * This is a preview only. The official decision is always made by the rules service running the
 * signed CEL source with cel-go.
 */

export class CelUnsupported extends Error {}
export class CelMissingFact extends Error {
  constructor(public fact: string) {
    super(`missing fact ${fact}`);
  }
}

export type CelNode =
  | { k: "num"; v: number }
  | { k: "bool"; v: boolean }
  | { k: "fact"; name: string }
  | { k: "un"; op: "!" | "-"; a: CelNode }
  | { k: "bin"; op: string; a: CelNode; b: CelNode }
  | { k: "cond"; c: CelNode; t: CelNode; f: CelNode };

type Tok = { t: "num"; v: number } | { t: "id"; v: string } | { t: "op"; v: string };

const MAX_LEN = 2000;
const MAX_DEPTH = 64;
const OPS = ["&&", "||", "==", "!=", "<=", ">=", "<", ">", "!", "+", "-", "*", "/", "%", "?", ":", "(", ")", "."];

function tokenize(src: string): Tok[] {
  if (src.length > MAX_LEN) throw new CelUnsupported("expression too long");
  const out: Tok[] = [];
  let i = 0;
  while (i < src.length) {
    const ch = src[i];
    if (/\s/.test(ch)) {
      i++;
      continue;
    }
    const num = /^\d+(\.\d+)?([eE][+-]?\d+)?/.exec(src.slice(i));
    if (num) {
      out.push({ t: "num", v: Number(num[0]) });
      i += num[0].length;
      continue;
    }
    const id = /^[A-Za-z_][A-Za-z0-9_]*/.exec(src.slice(i));
    if (id) {
      out.push({ t: "id", v: id[0] });
      i += id[0].length;
      continue;
    }
    const op = OPS.find((o) => src.startsWith(o, i));
    if (!op) throw new CelUnsupported(`unsupported character ${JSON.stringify(ch)}`);
    out.push({ t: "op", v: op });
    i += op.length;
  }
  return out;
}

export function parseCel(src: string): CelNode {
  const toks = tokenize(src);
  let pos = 0;
  let depth = 0;
  const peek = () => toks[pos];
  const isOp = (v: string) => peek()?.t === "op" && peek()!.v === v;
  const take = (v: string) => {
    if (!isOp(v)) throw new CelUnsupported(`expected ${v}`);
    pos++;
  };
  const enter = () => {
    if (++depth > MAX_DEPTH) throw new CelUnsupported("expression nested too deeply");
  };

  function ternary(): CelNode {
    enter();
    const c = or();
    if (isOp("?")) {
      pos++;
      const t = ternary();
      take(":");
      const f = ternary();
      depth--;
      return { k: "cond", c, t, f };
    }
    depth--;
    return c;
  }
  const left = (next: () => CelNode, ops: string[]) => () => {
    let a = next();
    for (let tk = peek(); tk?.t === "op" && ops.includes(tk.v); tk = peek()) {
      const op = tk.v;
      pos++;
      a = { k: "bin", op, a, b: next() };
    }
    return a;
  };
  const unary = (): CelNode => {
    if (isOp("!") || isOp("-")) {
      const op = (toks[pos++] as { v: string }).v as "!" | "-";
      enter();
      const a = unary();
      depth--;
      return { k: "un", op, a };
    }
    return primary();
  };
  const mul = left(unary, ["*", "/", "%"]);
  const add = left(mul, ["+", "-"]);
  const rel = left(add, ["<", "<=", ">", ">=", "==", "!="]);
  const and = left(rel, ["&&"]);
  const or = left(and, ["||"]);

  function primary(): CelNode {
    const tk = peek();
    if (!tk) throw new CelUnsupported("unexpected end of expression");
    if (tk.t === "num") {
      pos++;
      return { k: "num", v: tk.v };
    }
    if (tk.t === "op" && tk.v === "(") {
      pos++;
      const e = ternary();
      take(")");
      return e;
    }
    if (tk.t === "id") {
      pos++;
      if (tk.v === "true" || tk.v === "false") return { k: "bool", v: tk.v === "true" };
      if (tk.v === "facts" && isOp(".")) {
        pos++;
        const name = peek();
        if (name?.t !== "id") throw new CelUnsupported("expected a fact name after facts.");
        pos++;
        if (isOp(".") || isOp("(")) throw new CelUnsupported("only plain facts are supported");
        return { k: "fact", name: name.v };
      }
      throw new CelUnsupported(`unsupported name ${tk.v}`);
    }
    throw new CelUnsupported(`unexpected ${tk.v}`);
  }

  const node = ternary();
  if (pos !== toks.length) throw new CelUnsupported("unexpected text after the expression");
  return node;
}

type Val = number | boolean | string;

export function evalCel(n: CelNode, facts: Record<string, unknown>): Val {
  const num = (v: Val) => {
    if (typeof v !== "number" || !Number.isFinite(v)) throw new CelUnsupported("expected a number");
    return v;
  };
  const bool = (v: Val) => {
    if (typeof v !== "boolean") throw new CelUnsupported("expected true or false");
    return v;
  };
  switch (n.k) {
    case "num":
    case "bool":
      return n.v;
    case "fact": {
      if (!Object.prototype.hasOwnProperty.call(facts, n.name)) throw new CelMissingFact(n.name);
      const v = facts[n.name];
      if (typeof v !== "number" && typeof v !== "boolean" && typeof v !== "string") throw new CelUnsupported(`fact ${n.name} has an unsupported type`);
      return v;
    }
    case "un":
      return n.op === "!" ? !bool(evalCel(n.a, facts)) : -num(evalCel(n.a, facts));
    case "cond":
      return bool(evalCel(n.c, facts)) ? evalCel(n.t, facts) : evalCel(n.f, facts);
    case "bin": {
      if (n.op === "&&") return bool(evalCel(n.a, facts)) && bool(evalCel(n.b, facts));
      if (n.op === "||") return bool(evalCel(n.a, facts)) || bool(evalCel(n.b, facts));
      const a = evalCel(n.a, facts);
      const b = evalCel(n.b, facts);
      if (n.op === "==" || n.op === "!=") {
        if (typeof a !== typeof b) throw new CelUnsupported("cannot compare different kinds of value");
        return n.op === "==" ? a === b : a !== b;
      }
      const x = num(a);
      const y = num(b);
      switch (n.op) {
        case "<": return x < y;
        case "<=": return x <= y;
        case ">": return x > y;
        case ">=": return x >= y;
        case "+": return x + y;
        case "-": return x - y;
        case "*": return x * y;
        case "/":
          if (y === 0) throw new CelUnsupported("division by zero");
          return x / y;
        case "%":
          if (y === 0) throw new CelUnsupported("division by zero");
          return x % y;
      }
      throw new CelUnsupported(`unsupported operator ${n.op}`);
    }
  }
}

/** Fact names an expression reads, in the order they first appear. */
export function factsUsed(n: CelNode, out: string[] = []): string[] {
  switch (n.k) {
    case "fact":
      if (!out.includes(n.name)) out.push(n.name);
      break;
    case "un":
      factsUsed(n.a, out);
      break;
    case "bin":
      factsUsed(n.a, out);
      factsUsed(n.b, out);
      break;
    case "cond":
      factsUsed(n.c, out);
      factsUsed(n.t, out);
      factsUsed(n.f, out);
      break;
  }
  return out;
}

export type RuleSource = {
  eligible: string;
  amount: string;
  reasons?: Record<string, string>;
  reason_texts?: Record<string, string>;
  human_review_above_usd: number;
  /** The most the rule may award to one case; rules published before it existed have none. */
  max_award_usd?: number;
};

export type Preview =
  | { status: "eligible"; amount: number; needsHuman: boolean; reason: string }
  | { status: "not_eligible"; reasonCode: string; reason: string }
  | { status: "unknown"; missing: string[]; why: string };

/** Mirrors the rules service's Evaluate (services/api/rules.go) on the supported subset. */
export function previewRule(rule: RuleSource, facts: Record<string, unknown>): Preview {
  try {
    const eligible = parseCel(rule.eligible);
    const amount = parseCel(rule.amount);
    const missing = [...factsUsed(eligible), ...factsUsed(amount)].filter((f, i, all) => all.indexOf(f) === i && !(f in facts));
    // Only demand what the eligibility test reads; the amount is computed only for the eligible.
    const missingForTest = factsUsed(eligible).filter((f) => !(f in facts));
    if (missingForTest.length) return { status: "unknown", missing: missingForTest, why: "Some answers are missing." };

    if (evalCel(eligible, facts) !== true) {
      let code = "not_eligible";
      for (const c of Object.keys(rule.reasons ?? {}).sort()) {
        try {
          if (evalCel(parseCel(rule.reasons![c]), facts) === true) {
            code = c;
            break;
          }
        } catch {
          // a reason we cannot work out here just isn't shown
        }
      }
      const reason = rule.reason_texts?.[code] ?? "Not eligible under this programme's published rule.";
      return { status: "not_eligible", reasonCode: code, reason };
    }

    if (missing.length) return { status: "unknown", missing, why: "Some answers are missing." };
    const raw = evalCel(amount, facts);
    if (typeof raw !== "number" || !Number.isFinite(raw)) throw new CelUnsupported("amount is not a number");
    let amt = roundCents(raw);
    if (amt <= 0) return { status: "not_eligible", reasonCode: "no_amount", reason: "The rule awards no amount for these answers." };
    // The rule's own ceiling, as the server applies it: one case is never awarded more than this.
    if (rule.max_award_usd && rule.max_award_usd > 0 && amt > rule.max_award_usd) amt = rule.max_award_usd;
    const needsHuman = amt > rule.human_review_above_usd;
    return { status: "eligible", amount: amt, needsHuman, reason: rule.reason_texts?.eligible ?? "Likely eligible under this programme's published rule." };
  } catch (e) {
    if (e instanceof CelMissingFact) return { status: "unknown", missing: [e.fact], why: "Some answers are missing." };
    return { status: "unknown", missing: [], why: "This programme's rule can't be checked in the browser. Apply to find out." };
  }
}
