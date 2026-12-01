"use client";

// ME ID status under the wallet field, and a way to make a wallet here for someone who has none.
// The recovery phrase is made in this browser and held only in this component's state: it is
// shown once and dropped when the address is used. Nothing here sends it anywhere.
import { useEffect, useState } from "react";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { describeMeId, getMeId, type MeIdLine } from "@/lib/me";
import { ME_PASS_URL, addressFromPhrase, newRecoveryPhrase } from "@/lib/wallet";

const ADDRESS = /^[a-z0-9]{1,83}1[a-z0-9]{6,}$/;

/** Looks the address up (after the person stops typing) and says where its ME ID stands. */
export function MeIdStatusLine({ address }: { address: string }) {
  const [line, setLine] = useState<MeIdLine | null>(null);
  useEffect(() => {
    setLine(null);
    const a = address.trim();
    if (!a.startsWith("me1") || !ADDRESS.test(a)) return;
    let live = true;
    const t = setTimeout(() => {
      getMeId(a).then((s) => live && setLine(describeMeId(s)));
    }, 500);
    return () => {
      live = false;
      clearTimeout(t);
    };
  }, [address]);
  if (!line) return null;
  const Icon = line.tone === "ok" ? CheckIcon : line.tone === "warn" ? BlockIcon : InfoIcon;
  return (
    <span className={`status ${line.tone === "ok" ? "status-ok" : line.tone === "warn" ? "status-warn" : "status-quiet"}`} role="status" style={{ marginTop: 4 }}>
      <Icon size={14} />
      {line.text}
    </span>
  );
}

/** Make a wallet here, or go and use ME Pass. onUse receives the new address only. */
export function WalletHelp({ onUse }: { onUse: (address: string) => void }) {
  const [phrase, setPhrase] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const address = phrase ? addressFromPhrase(phrase) : "";
  return (
    <div className="stack-8" style={{ marginTop: 8 }}>
      <p className="caption">
        No wallet yet? Get one in{" "}
        <a href={ME_PASS_URL} target="_blank" rel="noopener noreferrer">
          ME Pass
        </a>
        , the official ME wallet, where you can also create your ME ID. Or make a simple one here.
      </p>
      {!phrase ? (
        <button type="button" className="btn btn-secondary btn-compact" onClick={() => { setSaved(false); setPhrase(newRecoveryPhrase()); }}>
          Make a wallet here
        </button>
      ) : (
        <div className="stack-8" role="group" aria-label="Your new wallet">
          <p className="status status-warn">
            <BlockIcon size={14} />
            Write these 12 words down, in order, somewhere safe. They are made in your browser; we never see them and cannot recover them. Anyone who has them controls the wallet.
          </p>
          <p className="mono" data-testid="recovery-phrase" style={{ userSelect: "all", lineHeight: 1.7 }}>{phrase}</p>
          <p className="caption mono">{address}</p>
          <label style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <input type="checkbox" checked={saved} onChange={(e) => setSaved(e.target.checked)} />
            <span>I have written the 12 words down</span>
          </label>
          <div style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn btn-primary btn-compact" disabled={!saved} onClick={() => { onUse(address); setPhrase(null); }}>
              Use this address
            </button>
            <button type="button" className="btn btn-ghost btn-compact" onClick={() => setPhrase(null)}>
              Cancel
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
