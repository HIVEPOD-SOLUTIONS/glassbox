/* tslint:disable */
/* eslint-disable */

/**
 * Append leaf hashes (`sha256:<hex>` array) to a frontier (`{"size","hashes"}` JSON; pass
 * `{"size":0,"hashes":[]}` to start). Returns the new frontier as JSON.
 */
export function frontierExtend(frontier_json: string, leaves_json: string): string;

/**
 * The Merkle root (`sha256:<hex>`) of a frontier.
 */
export function frontierRoot(frontier_json: string): string;

/**
 * RFC 8785 canonical form of a JSON document.
 */
export function jcs(json: string): string;

/**
 * `sha256:<hex>` leaf hash of a record (envelope including sig).
 */
export function leafHash(record_json: string): string;

/**
 * Merkle root (`sha256:<hex>`) of `leaves_json`, a JSON array of `sha256:<hex>` leaf hashes.
 */
export function merkleRoot(leaves_json: string): string;

/**
 * Verify a payout approval; `now` is an RFC 3339 instant (e.g. `new Date().toISOString()`).
 */
export function verifyApproval(approval_json: string, rules_did: string, case_id: string, now: string): string;

/**
 * Verify a checkpoint's note and signature. Returns `{"ok":bool,"error"?:string}`.
 */
export function verifyCheckpoint(checkpoint_json: string): string;

/**
 * Check one page of entries starting at `start`. Returns `{"ok","leaves":[..],"bad":[..]}`.
 */
export function verifyChunk(entries_json: string, start: number): string;

/**
 * `proof_json` is a JSON array of `sha256:<hex>`.
 */
export function verifyConsistency(first: number, second: number, root1: string, root2: string, proof_json: string): boolean;

/**
 * `proof_json` is a JSON array of `sha256:<hex>`.
 */
export function verifyInclusion(leaf: string, index: number, size: number, proof_json: string, root: string): boolean;

/**
 * Check every record's hash and signature and the Merkle root of the whole log against a signed
 * checkpoint. Returns `{"ok","size","root_ok","bad":[{"index","error"}]}` as JSON.
 */
export function verifyLog(entries_json: string, checkpoint_json: string): string;

/**
 * Verify a record's signature. Returns `{"ok":bool,"error"?:string}`.
 */
export function verifyRecordSig(record_json: string): string;

export type InitInput = RequestInfo | URL | Response | BufferSource | WebAssembly.Module;

export interface InitOutput {
    readonly memory: WebAssembly.Memory;
    readonly frontierExtend: (a: number, b: number, c: number, d: number) => [number, number, number, number];
    readonly frontierRoot: (a: number, b: number) => [number, number, number, number];
    readonly jcs: (a: number, b: number) => [number, number, number, number];
    readonly leafHash: (a: number, b: number) => [number, number, number, number];
    readonly merkleRoot: (a: number, b: number) => [number, number, number, number];
    readonly verifyApproval: (a: number, b: number, c: number, d: number, e: number, f: number, g: number, h: number) => [number, number];
    readonly verifyCheckpoint: (a: number, b: number) => [number, number];
    readonly verifyChunk: (a: number, b: number, c: number) => [number, number];
    readonly verifyConsistency: (a: number, b: number, c: number, d: number, e: number, f: number, g: number, h: number) => number;
    readonly verifyInclusion: (a: number, b: number, c: number, d: number, e: number, f: number, g: number, h: number) => number;
    readonly verifyLog: (a: number, b: number, c: number, d: number) => [number, number];
    readonly verifyRecordSig: (a: number, b: number) => [number, number];
    readonly __wbindgen_externrefs: WebAssembly.Table;
    readonly __wbindgen_malloc: (a: number, b: number) => number;
    readonly __wbindgen_realloc: (a: number, b: number, c: number, d: number) => number;
    readonly __wbindgen_free: (a: number, b: number, c: number) => void;
    readonly __externref_table_dealloc: (a: number) => void;
    readonly __wbindgen_start: () => void;
}

export type SyncInitInput = BufferSource | WebAssembly.Module;

/**
 * Instantiates the given `module`, which can either be bytes or
 * a precompiled `WebAssembly.Module`.
 *
 * @param {{ module: SyncInitInput }} module - Passing `SyncInitInput` directly is deprecated.
 *
 * @returns {InitOutput}
 */
export function initSync(module: { module: SyncInitInput } | SyncInitInput): InitOutput;

/**
 * If `module_or_path` is {RequestInfo} or {URL}, makes a request and
 * for everything else, calls `WebAssembly.instantiate` directly.
 *
 * @param {{ module_or_path: InitInput | Promise<InitInput> }} module_or_path - Passing `InitInput` directly is deprecated.
 *
 * @returns {Promise<InitOutput>}
 */
export default function __wbg_init (module_or_path?: { module_or_path: InitInput | Promise<InitInput> } | InitInput | Promise<InitInput>): Promise<InitOutput>;
