/**
 * The Rust verifier (crates/verifier) compiled to WASM. It is the primary implementation for every
 * browser check; lib/verify.ts falls back to WebCrypto only if the module cannot be loaded.
 * Regenerate the bindings in src/verifier-wasm with `make wasm`.
 */
type Verifier = typeof import("../verifier-wasm/verifier");

let loading: Promise<Verifier | null> | null = null;

export function loadVerifier(): Promise<Verifier | null> {
  if (typeof window === "undefined") return Promise.resolve(null);
  loading ??= (async () => {
    try {
      const mod = await import("../verifier-wasm/verifier");
      await mod.default();
      return mod;
    } catch (e) {
      console.warn("WASM verifier unavailable, using WebCrypto", e);
      return null;
    }
  })();
  return loading;
}

export type Verdict = { ok: boolean; error?: string };
export const parseVerdict = (s: string): Verdict => JSON.parse(s) as Verdict;
