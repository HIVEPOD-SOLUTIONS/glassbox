// Shared test fixtures: the Go-generated vectors (lib/testdata/vectors.json), the WASM modules
// initialised from disk (Node cannot fetch them by URL), and a stand-in for the browser's storage.
import fs from "node:fs";
import path from "node:path";
import { vi } from "vitest";
import * as verifier from "../verifier-wasm/verifier";
import * as delegation from "../delegation-wasm/delegation";
import { useDelegation, useVerifier } from "../lib/wasm-verifier";

const root = path.resolve(__dirname, "../..");

export const vectors = JSON.parse(fs.readFileSync(path.resolve(root, "../lib/testdata/vectors.json"), "utf8"));

export function loadWasm() {
  verifier.initSync({ module: fs.readFileSync(path.resolve(root, "src/verifier-wasm/verifier_bg.wasm")) });
  delegation.initSync({ module: fs.readFileSync(path.resolve(root, "src/delegation-wasm/delegation_bg.wasm")) });
  useVerifier(verifier);
  useDelegation(delegation);
  return { verifier, delegation };
}

export function fakeStorage() {
  const m = new Map<string, string>();
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => m.get(k) ?? null,
    setItem: (k: string, v: string) => void m.set(k, v),
    removeItem: (k: string) => void m.delete(k),
  });
  return m;
}

/** The first 13 vector records as log entries, and the valid size-13 checkpoint over them. */
export function vectorLog() {
  const entries = vectors.records.slice(0, 13).map((r: { leaf_hash: string; record: unknown }, index: number) => ({ index, leaf_hash: r.leaf_hash, record: r.record }));
  const head = vectors.checkpoints[0].checkpoint;
  return { entries, head };
}

/** A fetch stand-in: path suffix to a JSON body (or a Response-like status). */
export function stubFetch(routes: Record<string, unknown | ((url: URL) => unknown)>) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      const url = new URL(input);
      calls.push(url.pathname + url.search);
      const key = Object.keys(routes).find((k) => url.pathname.startsWith(k));
      if (!key) return { ok: false, status: 404, json: async () => ({}) };
      const body = typeof routes[key] === "function" ? (routes[key] as (u: URL) => unknown)(url) : routes[key];
      if (body && typeof body === "object" && "__status" in body) return { ok: false, status: (body as { __status: number }).__status, json: async () => ({}) };
      return { ok: true, status: 200, json: async () => body };
    }),
  );
  return calls;
}
