"use client";

// The hero picture: four signed records that seal one after another. Click (or Tab to) a block to see what it proves.
// It cycles by itself until someone touches it, and never cycles for people who ask for reduced motion.
import { useEffect, useRef, useState, type CSSProperties } from "react";
import { usePrefersReducedMotion } from "./motion";

const BLOCKS = [
  { type: "donation.received", who: "api key", title: "A gift arrives", proof: "Signed by the API. With verified payments on, a gift needs a payment reference before it counts.", hash: "9f3a…c21e" },
  { type: "case.decision", who: "rules key", title: "A published rule decides", proof: "Signed by the rules key. The AI reads the application; a signed rule makes the decision.", hash: "41be…07d9" },
  { type: "payout.sent", who: "payout key", title: "Paid inside signed limits", proof: "Signed by the payout key, after the gateway matched a signed approval and its caps.", hash: "b7c0…5a38" },
  { type: "checkpoint.anchor", who: "anchor key", title: "Anchored on ME", proof: "The log's root is written to ME Network, so earlier records cannot be quietly rewritten.", hash: "e215…8f46" },
] as const;

export function HeroChain() {
  const reduced = usePrefersReducedMotion();
  const stage = useRef<HTMLDivElement>(null);
  const [sel, setSel] = useState(0);
  const [touched, setTouched] = useState(false);

  useEffect(() => {
    if (touched || reduced) return;
    const t = window.setInterval(() => {
      if (!document.hidden) setSel((s) => (s + 1) % BLOCKS.length);
    }, 3600);
    return () => window.clearInterval(t);
  }, [touched, reduced]);

  function glow(e: React.PointerEvent<HTMLDivElement>) {
    const el = stage.current;
    if (!el) return;
    const r = el.getBoundingClientRect();
    el.style.setProperty("--mx", `${e.clientX - r.left}px`);
    el.style.setProperty("--my", `${e.clientY - r.top}px`);
  }

  const b = BLOCKS[sel];
  return (
    <div ref={stage} className="lp-stage" onPointerMove={glow} onPointerDown={() => setTouched(true)} onFocusCapture={() => setTouched(true)}>
      <div className="lp-stage-bar">
        <span className="lp-dot" aria-hidden />
        <span className="lp-tag">Example records</span>
      </div>
      <ol className="lp-chain" aria-label="One gift, four signed records">
        {BLOCKS.map((blk, i) => (
          <li key={blk.type} className="lp-chain-item lp-rise" style={{ "--d": 520 + i * 170 } as CSSProperties}>
            <button
              type="button"
              className={`lp-block${sel === i ? " on" : ""}`}
              aria-pressed={sel === i}
              onClick={() => {
                setTouched(true);
                setSel(i);
              }}
            >
              <span className="lp-block-n">#{i + 1}</span>
              <span className="lp-block-main">
                <span className="lp-block-type">{blk.type}</span>
                <span className="lp-block-title">{blk.title}</span>
              </span>
              <span className="lp-block-hash">{blk.hash}</span>
            </button>
            {i < BLOCKS.length - 1 && <span className="lp-link" aria-hidden style={{ "--d": 640 + i * 170 } as CSSProperties} />}
          </li>
        ))}
      </ol>
      <div className="lp-inspect" aria-live="polite">
        <p className="lp-inspect-k">
          {b.type} <span>signed by the {b.who}</span>
        </p>
        <p className="lp-inspect-v">{b.proof}</p>
      </div>
    </div>
  );
}
