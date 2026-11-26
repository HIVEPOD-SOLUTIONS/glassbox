/**
 * The Rust verifier (crates/verifier) compiled to WASM. It is the primary implementation for every
 * browser check; lib/verify.ts falls back to WebCrypto only if the module cannot be loaded.
 * Regenerate the bindings in src/verifier-wasm with `make wasm`.
 */
type Verifier = typeof import("../verifier-wasm/verifier");

let loading: Promise<Verifier | null> | null = null;

/** Tests hand in an already-initialised module (Node cannot fetch the .wasm by URL). */
export function useVerifier(mod: Verifier | null) {
  loading = Promise.resolve(mod);
}

export function loadVerifier(): Promise<Verifier | null> {
  if (loading) return loading;
  if (typeof window === "undefined") return Promise.resolve(null);
  loading = (async () => {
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

type Delegation = typeof import("../delegation-wasm/delegation");
let loadingDelegation: Promise<Delegation | null> | null = null;

export function useDelegation(mod: Delegation | null) {
  loadingDelegation = Promise.resolve(mod);
}

/** The Biscuit delegation crate compiled to WASM (about 2 MB), loaded only when a token is inspected. */
export function loadDelegation(): Promise<Delegation | null> {
  if (loadingDelegation) return loadingDelegation;
  if (typeof window === "undefined") return Promise.resolve(null);
  loadingDelegation = (async () => {
    try {
      const mod = await import("../delegation-wasm/delegation");
      await mod.default();
      return mod;
    } catch (e) {
      console.warn("WASM delegation module unavailable", e);
      return null;
    }
  })();
  return loadingDelegation;
}
