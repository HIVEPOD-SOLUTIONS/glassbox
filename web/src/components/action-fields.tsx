"use client";

import type { FormValues } from "@/lib/treasury";
import type { TreasuryActionDef } from "@/lib/treasury-types";

/** The parameter inputs of one treasury action, shared by the request form and the multisig command builder. */
export function ActionFields({ def, values, setValues }: { def: TreasuryActionDef; values: FormValues; setValues: (v: FormValues) => void }) {
  return (
    <>
      {def.params.map((p) => (
        <label key={p.name} className="field">
          <span className="label">{p.label}</span>
          {p.kind === "bool" ? (
            <input type="checkbox" checked={values[p.name] === true} onChange={(e) => setValues({ ...values, [p.name]: e.target.checked })} aria-label={p.label} />
          ) : p.kind === "addresses" ? (
            <textarea className="input mono" rows={2} value={String(values[p.name] ?? "")} onChange={(e) => setValues({ ...values, [p.name]: e.target.value })} aria-label={p.label} autoCapitalize="off" spellCheck={false} />
          ) : (
            <input className={`input ${p.kind === "address" || p.kind === "pubkey" ? "mono" : ""}`} inputMode={p.kind === "uint" ? "numeric" : undefined} value={String(values[p.name] ?? "")} onChange={(e) => setValues({ ...values, [p.name]: e.target.value })} aria-label={p.label} autoCapitalize="off" autoComplete="off" spellCheck={false} />
          )}
          {p.help && <span className="caption">{p.help}</span>}
        </label>
      ))}
    </>
  );
}
