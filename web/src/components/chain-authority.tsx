"use client";

import { useEffect, useMemo, useState } from "react";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { ActionFields } from "@/components/action-fields";
import { staffCall } from "@/lib/staff";
import { buildParams, emptyValues, type FormValues } from "@/lib/treasury";
import { describeThreshold, proposalCommands, proposalsOf, shortAddr, votersOf } from "@/lib/multisig-view";
import type { MultisigCommand, TreasuryActionDef, TreasuryChainStatus } from "@/lib/treasury-types";

type Configured = Extract<TreasuryChainStatus, { configured: true }>;

/** Who may change what: the treasury's own administrator, the account that may migrate its code, and the multisig that holds them. */
export function AuthorityPanel({ status }: { status: Configured }) {
  const ms = status.multisig;
  const voters = votersOf(ms?.voters);
  const proposals = proposalsOf(ms?.proposals);
  const cosmwasmAdminIsMultisig = !!ms && status.contract_info?.admin === ms.contract;
  return (
    <section className="panel" aria-labelledby="authority">
      <div className="panel-head">
        <h2 id="authority" className="section-heading">Who holds the powers</h2>
        {ms && <span className={`badge ${status.admin_is_multisig && cosmwasmAdminIsMultisig ? "badge-ok" : "badge-warn"}`}>{status.admin_is_multisig && cosmwasmAdminIsMultisig ? "Held by the multisig" : "Not fully with the multisig"}</span>}
      </div>
      <p className="small">
        The <strong>administrator</strong> changes the treasury&apos;s settings (pause, delays, ME ID rules, sweeps). The <strong>code admin</strong> may migrate the contract to
        any code, bypassing every delay, so it matters most.
      </p>
      <dl style={{ marginTop: 12, marginBottom: 0 }}>
        <Item k="Administrator" v={status.config.admin ?? "none"} tag={status.admin_is_multisig ? "multisig" : undefined} />
        <Item
          k="Code admin (may migrate the contract)"
          v={status.contract_info ? status.contract_info.admin || "none (cannot be migrated)" : status.contract_info_error ?? "unknown"}
          tag={cosmwasmAdminIsMultisig ? "multisig" : undefined}
        />
        <Item k="Contract code" v={status.contract_info ? `code ${status.contract_info.code_id}` : "unknown"} plain />
      </dl>
      {!ms && <p className="caption" style={{ marginTop: 8 }}>No multisig is configured on this server (ME_MULTISIG_CONTRACT), so only the single administrator above is shown.</p>}
      {ms && (
        <div style={{ marginTop: 16 }} data-testid="multisig">
          <h3 className="label" style={{ marginBottom: 4 }}>Multisig</h3>
          <p className="caption mono" style={{ wordBreak: "break-all" }}>{ms.contract}</p>
          <p className="small">
            Needs <strong data-testid="threshold">{describeThreshold(ms.threshold)}</strong> members to agree.
            {ms.info && !ms.info.admin && " It has no code admin of its own, so it cannot be migrated."}
          </p>
          {voters.length > 0 && (
            <ul className="rows" aria-label="Multisig members">
              {voters.map((v) => (
                <li key={v.addr} className="row">
                  <div className="row-main"><p className="row-title mono" style={{ fontSize: 12, wordBreak: "break-all" }}>{v.addr}</p></div>
                  <span className="caption">weight {v.weight}</span>
                </li>
              ))}
            </ul>
          )}
          <h3 className="label" style={{ margin: "12px 0 4px" }}>Recent proposals</h3>
          {proposals.length === 0 ? (
            <p className="small">None.</p>
          ) : (
            <ul className="rows" aria-label="Multisig proposals">
              {proposals.map((p) => {
                const cmd = proposalCommands(ms.contract, p);
                const text = cmd.vote ?? cmd.execute;
                return (
                  <li key={p.id} className="row" style={{ flexWrap: "wrap" }}>
                    <div className="row-main"><p className="row-title">#{p.id} {p.title}</p></div>
                    <span className={`badge ${p.status === "executed" ? "badge-ok" : p.status === "rejected" ? "badge-bad" : "badge-warn"}`}>{p.status}</span>
                    {text && (
                      <details style={{ flexBasis: "100%" }}>
                        <summary className="caption">{cmd.vote ? "How a member votes" : "How to execute it"}</summary>
                        <p className="mono" style={{ fontSize: 12, wordBreak: "break-all", margin: "4px 0" }} data-testid={`proposal-${p.id}-command`}>{text}</p>
                        <p className="caption">Run with the chain settings and your own member key (ME_ADMIN_KEY_HEX). Nothing is sent from this page, and no key is ever entered here.</p>
                      </details>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
          {ms.errors && ms.errors.length > 0 && <p className="status status-error"><BlockIcon size={14} />Part of the multisig could not be read: {ms.errors.join("; ")}</p>}
        </div>
      )}
    </section>
  );
}

function Item({ k, v, tag, plain }: { k: string; v: string; tag?: string; plain?: boolean }) {
  return (
    <div className="row" style={{ justifyContent: "space-between", gap: 16 }}>
      <dt className="small">{k}</dt>
      <dd className={plain ? undefined : "mono"} style={{ margin: 0, textAlign: "right", wordBreak: "break-all", fontSize: plain ? undefined : 12 }}>
        {v} {tag && <span className="badge badge-ok" style={{ marginLeft: 6 }}>{tag}</span>}
      </dd>
    </div>
  );
}

/**
 * Turns a treasury change into the commands a multisig member runs. The server never holds a member's key: it builds the exact
 * message (the same builder the signing path uses) and prints propose, vote and execute commands. Nothing is sent from here.
 */
export function MultisigCommandBuilder({ catalog }: { catalog: TreasuryActionDef[] }) {
  const [name, setName] = useState("");
  const [values, setValues] = useState<FormValues>({});
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<MultisigCommand | null>(null);
  const def = useMemo(() => catalog.find((a) => a.name === name), [catalog, name]);
  useEffect(() => {
    setValues(def ? emptyValues(def.params) : {});
    setErr("");
    setResult(null);
  }, [def]);

  async function build() {
    if (!def) return;
    const { params, error } = buildParams(def, values);
    if (error) return setErr(error);
    setErr("");
    setBusy(true);
    try {
      setResult(await staffCall<MultisigCommand>("/v1/treasury/multisig-command", "POST", { action: def.name, params }));
    } catch (e) {
      setResult(null);
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="panel stack-16" aria-labelledby="msbuild">
      <h2 id="msbuild" className="section-heading">Change it through the multisig</h2>
      <p className="notice"><InfoIcon /><span>The multisig is the administrator, so a change is a proposal that members vote on with their own keys. This builds the exact commands. Nothing is sent from this page.</span></p>
      <label className="field">
        <span className="label">What to change</span>
        <select className="input" value={name} onChange={(e) => setName(e.target.value)} aria-label="What to change through the multisig">
          <option value="">Choose an action</option>
          {catalog.map((a) => <option key={a.name} value={a.name}>{a.label}</option>)}
        </select>
      </label>
      {def && (
        <>
          <p className="small">{def.description}</p>
          <p className="caption">{def.timing}</p>
          <ActionFields def={def} values={values} setValues={setValues} />
          {err && <p className="status status-error" role="alert"><BlockIcon size={14} />{err}</p>}
          <button className="btn btn-primary" disabled={busy} onClick={build}>{busy ? "Working" : "Build the commands"}</button>
        </>
      )}
      {result && <CommandList result={result} />}
    </section>
  );
}

function CommandList({ result }: { result: MultisigCommand }) {
  const [copied, setCopied] = useState(-1);
  async function copy(i: number, text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(i);
      setTimeout(() => setCopied(-1), 1500);
    } catch {
      setCopied(-2);
    }
  }
  return (
    <div data-testid="multisig-commands">
      <p className="status status-ok" role="status"><CheckIcon size={14} />Message built for {result.label}. {result.note}</p>
      <p className="label">The message the treasury will receive</p>
      <pre className="code">{JSON.stringify(result.message, null, 2)}</pre>
      <p className="label" style={{ marginTop: 12 }}>Run these, in order</p>
      <ol style={{ paddingLeft: 20, display: "grid", gap: 12 }}>
        {result.commands.map((c, i) => (
          <li key={i}>
            <pre className="code" style={{ whiteSpace: "pre-wrap", wordBreak: "break-all" }}>{c}</pre>
            <button className="text-action" onClick={() => copy(i, c)}>{copied === i ? "Copied" : copied === -2 ? "Copy failed: select it by hand" : "Copy"}</button>
          </li>
        ))}
      </ol>
      <p className="caption">Members of the multisig ({shortAddr(result.multisig)}) run the vote and execute steps with their own keys. PROPOSAL_ID is printed by the propose step.</p>
    </div>
  );
}
