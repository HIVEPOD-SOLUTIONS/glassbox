/**
 * Hardware attestation of model inference, checked in this browser.
 *
 * The Rust verifier (crates/attest, compiled to WASM, src/attest-wasm; regenerate with `make wasm`)
 * checks an AWS Nitro attestation document: its COSE signature, the certificate chain up to the
 * pinned AWS Nitro root, the enclave image measurements (PCRs) against the policy in the model's
 * manifest on the log, freshness, and that the document attests this receipt's output and key.
 *
 * What this file never does is claim more than was checked: every result says which checks ran, and
 * "AWS" is only claimed when the chain ended at the real AWS root (by fingerprint), never at a test root.
 */
import type { LogEntry } from "./demo-data";

type Attest = typeof import("../attest-wasm/attest");

/** SHA-256 of the AWS Nitro Enclaves root certificate (G1), as published by AWS. */
export const AWS_ROOT_SHA256 = "641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b";

let loading: Promise<Attest | null> | null = null;

/** Tests hand in an already-initialised module (Node cannot fetch the .wasm by URL). */
export function useAttest(mod: Attest | null) {
  loading = Promise.resolve(mod);
}

export function loadAttest(): Promise<Attest | null> {
  if (loading) return loading;
  if (typeof window === "undefined") return Promise.resolve(null);
  loading = (async () => {
    try {
      const mod = await import("../attest-wasm/attest");
      await mod.default();
      return mod;
    } catch (e) {
      console.warn("WASM attestation verifier unavailable", e);
      return null;
    }
  })();
  return loading;
}

/** Plain-language meaning of each error code (the Go table in lib/attest/explain.go says the same; a test keeps them in step). */
export const EXPLAIN: Record<string, string> = {
  bad_request: "the request was malformed",
  cbor_malformed: "the attestation document is not valid CBOR (it is damaged or cut short)",
  cose_malformed: "the attestation document is not a COSE_Sign1 signed message",
  cose_alg: "the attestation document is not signed with ES384, which AWS Nitro uses",
  doc_malformed: "the attestation document is missing a required field or has one of the wrong type",
  doc_digest: "the attestation document does not use SHA-384 for its measurements",
  doc_timestamp: "the attestation document has no valid timestamp",
  doc_pcrs: "the attestation document's measurements (PCRs) are malformed",
  doc_field_size: "a field of the attestation document is larger than AWS Nitro allows",
  cert_parse: "a certificate in the attestation document cannot be read",
  chain_root_mismatch: "the document's certificate chain does not start at the AWS Nitro root certificate, so it was not issued by AWS",
  chain_alg: "a certificate in the chain does not use ECDSA P-384 with SHA-384",
  chain_expired: "a certificate in the chain had expired when the document was checked",
  chain_not_yet_valid: "a certificate in the chain was not yet valid when the document was checked",
  chain_critical_extension: "a certificate has a critical extension this verifier does not understand",
  chain_not_ca: "a certificate in the chain is not allowed to act as a certificate authority (or the signing certificate is one)",
  chain_key_usage: "a certificate in the chain is not allowed to be used this way",
  chain_path_len: "the certificate chain is longer than the certificates above it allow",
  chain_signature: "a certificate in the chain was not signed by the certificate above it",
  cose_signature_invalid: "the attestation document's signature does not verify against its certificate: it was altered or not signed by the enclave platform",
  timestamp_future: "the attestation document is dated in the future",
  policy_type: "the model manifest asks for an attestation type this verifier does not support",
  policy_invalid: "the model manifest's attestation policy is malformed",
  pcr_missing: "the attestation document does not report a measurement the manifest requires",
  pcr_mismatch: "the enclave image's measurement is not the one the model manifest allows",
  stale: "the attestation document is older than the model manifest allows",
  receipt_type: "the receipt's attestation is not an aws-nitro attestation",
  receipt_invalid: "the receipt's attestation fields are malformed",
  receipt_digest_mismatch: "the receipt refers to a different attestation document than the one supplied",
  receipt_pcr_mismatch: "the measurements written in the receipt are not those in the attestation document",
  user_data_mismatch: "the attestation document does not attest this receipt's output",
  public_key_mismatch: "the attestation document is not for the enclave key that signed this receipt",
  nonce_mismatch: "the attestation document's nonce is not the expected one",
  enclave_sig_invalid: "the enclave's signature over this model call does not verify",
  root_pin_failed: "the trust root built into this verifier does not match the fingerprint AWS publishes",
};

export const explain = (code: string) => EXPLAIN[code] ?? "the attestation could not be verified";

/** The trust root to use: AWS's (the default, inside the WASM) unless a TEST root is configured outside production. */
export function resolveTestRoot(env: Record<string, string | undefined>): { pem?: string; error?: string } {
  const pem = env.ATTEST_TEST_ROOT_PEM?.trim();
  if (!pem) return {};
  const mode = (env.GLASSBOX_ENV ?? "").trim().toLowerCase();
  if (mode === "production" || mode === "prod" || (env.GLASSBOX_KEY_PROVIDER ?? "").toLowerCase() === "aws-kms")
    return { error: "A test attestation root (ATTEST_TEST_ROOT_PEM) is configured in a production environment. It is ignored, and no attestation result is shown until it is removed." };
  return { pem };
}

export type Policy = { type: string; pcr0: string; pcr1: string; pcr2: string; pcr8?: string; max_age_seconds: number };

/** The policy the model's manifest named when the receipt was logged: the latest model.manifest for the digest before the receipt. */
export function policyFor(manifests: LogEntry[], modelDigest: string, receiptIndex: number): { found: boolean; policy: Policy | null; manifestIndex?: number } {
  const m = manifests.filter((e) => e.record.type === "model.manifest" && e.record.body.model_digest === modelDigest && e.index < receiptIndex).sort((a, b) => a.index - b.index).at(-1);
  if (!m) return { found: false, policy: null };
  const p = m.record.body.attestation_policy;
  return { found: true, policy: p && typeof p === "object" ? (p as Policy) : null, manifestIndex: m.index };
}

export type Check =
  | { state: "unattested"; text: string }
  | { state: "verified"; text: string; detail: Detail }
  | { state: "failed"; text: string; code?: string }
  | { state: "unchecked"; text: string };

export type Detail = {
  moduleId: string;
  documentTime: string;
  pcr0: string;
  awsRoot: boolean;
  policyChecked: boolean;
  matchesManifest: boolean;
  manifestIndex?: number;
};

type Summary = { module_id: string; timestamp_ms: number; pcrs: Record<string, string>; root_sha256: string; policy_checked: boolean; receipt_checked: boolean };

export type Env = {
  verify: (requestJson: string) => string;
  fetchDoc: (ref: string) => Promise<Uint8Array | null>;
  /** PEM of a TEST root, or undefined to trust only AWS's. */
  testRootPem?: string;
};

const toB64 = (b: Uint8Array) => {
  let s = "";
  for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode(...b.subarray(i, i + 0x8000));
  return btoa(s);
};

export const sha256Hex = async (b: Uint8Array) =>
  [...new Uint8Array(await crypto.subtle.digest("SHA-256", b as BufferSource))].map((x) => x.toString(16).padStart(2, "0")).join("");

const short = (hex: string) => `${hex.slice(0, 12)}…${hex.slice(-6)}`;

/** Check one inference.receipt entry. `manifests` are the log's model.manifest entries. */
export async function checkReceipt(receipt: LogEntry, manifests: LogEntry[], env: Env): Promise<Check> {
  const b = receipt.record.body as Record<string, unknown>;
  if (b.mode !== "aws-nitro") {
    return { state: "unattested", text: "Not attested: this receipt names the model and code but nothing proves which hardware ran them." };
  }
  const att = b.attestation as Record<string, unknown> | null;
  const ref = b.attestation_ref;
  if (!att || typeof att.digest !== "string" || typeof ref !== "string") return { state: "failed", text: "Failed: the receipt claims aws-nitro but carries no attestation reference.", code: "receipt_invalid" };
  if (ref !== `/v1/attestations/${att.digest}`) return { state: "failed", text: "Failed: the receipt's attestation location does not match its attestation digest.", code: "receipt_invalid" };

  const doc = await env.fetchDoc(ref).catch(() => null);
  if (!doc) return { state: "unchecked", text: "Could not check: the attestation document could not be fetched, so nothing is claimed about this receipt." };
  if (`sha256:${await sha256Hex(doc)}` !== att.digest) return { state: "failed", text: "Failed: the document the server returned is not the one the receipt names (its hash differs).", code: "receipt_digest_mismatch" };

  const { found, policy, manifestIndex } = policyFor(manifests, String(b.model_digest), receipt.index);
  const ts = Date.parse(String(b.ts));
  if (Number.isNaN(ts)) return { state: "failed", text: "Failed: the receipt has no valid time.", code: "receipt_invalid" };
  const req = {
    document_b64: toB64(doc),
    now: Math.floor(ts / 1000), // judged at the moment the receipt was made, not today: a Nitro leaf certificate lives about three hours
    ...(env.testRootPem ? { root_pem: env.testRootPem } : {}),
    ...(policy ? { policy } : {}),
    receipt: { model_digest: b.model_digest, input_hash: b.input_hash, output_hash: b.output_hash, attestation: att },
  };
  let out: { ok: boolean; error?: string; detail?: string; summary?: Summary };
  try {
    out = JSON.parse(env.verify(JSON.stringify(req)));
  } catch {
    return { state: "unchecked", text: "Could not check: the verifier in this browser failed to run." };
  }
  if (!out.ok) {
    const code = out.error ?? "";
    return { state: "failed", code, text: `Failed: ${explain(code)}.` };
  }
  const s = out.summary!;
  const awsRoot = s.root_sha256 === AWS_ROOT_SHA256;
  return {
    state: "verified",
    text: policy
      ? awsRoot
        ? "Verified by AWS Nitro: signed by the Nitro hypervisor, running the enclave image the model's manifest allows."
        : "Verified against a TEST root, not AWS: this proves nothing about real hardware."
      : found
        ? "The document verifies, but the model's manifest names no enclave image, so which image ran was not checked."
        : "The document verifies, but no manifest for this model was on the log before the receipt, so which image ran was not checked.",
    detail: { moduleId: s.module_id, documentTime: new Date(s.timestamp_ms).toISOString(), pcr0: s.pcrs["0"] ?? "", awsRoot, policyChecked: s.policy_checked, matchesManifest: s.policy_checked, manifestIndex },
  };
}

export type Tally = { verified: number; failed: number; unattested: number; unchecked: number };
export const tally = (checks: Check[]): Tally => ({
  verified: checks.filter((c) => c.state === "verified").length,
  failed: checks.filter((c) => c.state === "failed").length,
  unattested: checks.filter((c) => c.state === "unattested").length,
  unchecked: checks.filter((c) => c.state === "unchecked").length,
});

export { short as shortHash };
