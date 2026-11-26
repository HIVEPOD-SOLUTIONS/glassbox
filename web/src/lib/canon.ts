/**
 * Canonical JSON and leaf hashing through the Rust verifier (WASM), so signing and verifying share
 * one RFC 8785 implementation. The pure-TypeScript versions in jcs.ts are the fallback.
 */
import { jcs, leafHash } from "./jcs";
import { loadVerifier } from "./wasm-verifier";

export async function canonical(value: unknown): Promise<string> {
  const wasm = await loadVerifier();
  return wasm ? wasm.jcs(JSON.stringify(value)) : jcs(value);
}

export async function leafHashOf(envelope: unknown): Promise<string> {
  const wasm = await loadVerifier();
  return wasm ? wasm.leafHash(JSON.stringify(envelope)) : leafHash(envelope);
}
