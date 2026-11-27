// The browser's attestation check: the WASM verifier against the cross-language vectors (made by
// lib/attest in Go, all synthetic), and the plain-language logic around it.
import fs from "node:fs";
import path from "node:path";
import { beforeAll, describe, expect, it } from "vitest";
import * as attestWasm from "../attest-wasm/attest";
import { AWS_ROOT_SHA256, EXPLAIN, checkReceipt, policyFor, resolveTestRoot, tally, useAttest, type Env } from "./attest";
import type { LogEntry } from "./demo-data";

const root = path.resolve(__dirname, "../..");
const vectors = JSON.parse(fs.readFileSync(path.resolve(root, "../lib/testdata/attest-vectors.json"), "utf8"));
type Case = { name: string; request: { document_b64: string; now: number; policy?: Record<string, unknown>; receipt?: { model_digest: string; input_hash: string; output_hash: string; attestation: Record<string, unknown> } }; expect: { ok: boolean; error?: string } };
const cases: Case[] = vectors.cases;
const find = (n: string) => cases.find((c) => c.name === n)!;

beforeAll(() => {
  attestWasm.initSync({ module: fs.readFileSync(path.resolve(root, "src/attest-wasm/attest_bg.wasm")) });
  useAttest(attestWasm);
});

describe("WASM attestation verifier against the Go vectors", () => {
  it("gives the same verdict as Go on every case", () => {
    expect(cases.length).toBeGreaterThanOrEqual(40);
    for (const c of cases) {
      const out = JSON.parse(attestWasm.verifyAttestation(JSON.stringify(c.request)));
      expect(out.ok, c.name).toBe(c.expect.ok);
      if (!c.expect.ok) expect(out.error, c.name).toBe(c.expect.error);
    }
  });

  it("pins the AWS Nitro root and agrees with the published fingerprint", () => {
    expect(attestWasm.pinnedRootSha256()).toBe(AWS_ROOT_SHA256);
    expect(AWS_ROOT_SHA256).toBe("641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b");
  });

  it("explains every error code in the same words as the Go table", () => {
    const go = fs.readFileSync(path.resolve(root, "../lib/attest/explain.go"), "utf8");
    const goTable = Object.fromEntries([...go.matchAll(/^\s*"([a-z_0-9]+)":\s+"(.*)",$/gm)].map((m) => [m[1], m[2]]));
    expect(Object.keys(goTable).sort()).toEqual(Object.keys(EXPLAIN).sort());
    for (const [k, v] of Object.entries(goTable)) expect(EXPLAIN[k], k).toBe(v);
    for (const c of cases) if (!c.expect.ok) expect(EXPLAIN[c.expect.error!], c.name).toBeTruthy();
  });
});

describe("which trust root the page uses", () => {
  const pem = vectors.test_root_pem as string;
  it("is AWS's unless a test root is explicitly configured", () => {
    expect(resolveTestRoot({})).toEqual({});
    expect(resolveTestRoot({ ATTEST_TEST_ROOT_PEM: "  " })).toEqual({});
    expect(resolveTestRoot({ ATTEST_TEST_ROOT_PEM: pem }).pem).toBe(pem.trim());
  });
  it("refuses the test root in production, however production is signalled", () => {
    for (const env of [{ GLASSBOX_ENV: "production" }, { GLASSBOX_ENV: " Prod " }, { GLASSBOX_KEY_PROVIDER: "aws-kms" }]) {
      const r = resolveTestRoot({ ...env, ATTEST_TEST_ROOT_PEM: pem });
      expect(r.pem).toBeUndefined();
      expect(r.error).toMatch(/production/);
    }
  });
});

// ---- receipts on the log ----

const valid = find("valid_receipt_with_policy").request;
const docBytes = Uint8Array.from(atob(valid.document_b64), (c) => c.charCodeAt(0));
const iso = new Date(valid.now * 1000).toISOString();
const body = (over: Record<string, unknown> = {}) => ({
  model_digest: valid.receipt!.model_digest, input_hash: valid.receipt!.input_hash, output_hash: valid.receipt!.output_hash, mode: "aws-nitro", ts: iso,
  attestation: valid.receipt!.attestation, attestation_ref: `/v1/attestations/${valid.receipt!.attestation.digest}`, ...over,
});
const entry = (index: number, type: string, b: Record<string, unknown>): LogEntry => ({ index, leaf_hash: `sha256:${index}`, record: { type, body: b } as unknown as LogEntry["record"] });
const manifest = (index = 1, policy: unknown = valid.policy) => entry(index, "model.manifest", { model_digest: valid.receipt!.model_digest, ...(policy ? { attestation_policy: policy } : {}) });
const receipt = (over: Record<string, unknown> = {}, index = 2) => entry(index, "inference.receipt", body(over));
const env = (over: Partial<Env> = {}): Env => ({ verify: (j) => attestWasm.verifyAttestation(j), fetchDoc: async () => docBytes, testRootPem: vectors.test_root_pem, ...over });

describe("checking a receipt in the browser", () => {
  it("verifies, and says it is against a TEST root, never claiming AWS", async () => {
    const c = await checkReceipt(receipt(), [manifest()], env());
    expect(c.state).toBe("verified");
    if (c.state !== "verified") return;
    expect(c.text).toMatch(/TEST root, not AWS/);
    expect(c.text).not.toMatch(/Verified by AWS/);
    expect(c.detail).toMatchObject({ awsRoot: false, policyChecked: true, manifestIndex: 1 });
    expect(c.detail.pcr0).toBe(valid.receipt!.attestation.pcr0);
  });

  it("with no test root only AWS is trusted, so a synthetic chain fails with the specific reason", async () => {
    const c = await checkReceipt(receipt(), [manifest()], env({ testRootPem: undefined }));
    expect(c).toMatchObject({ state: "failed", code: "chain_root_mismatch" });
    expect(c.text).toMatch(/not issued by AWS/);
  });

  it("fails when the image is not the one the manifest allows, and when the document was swapped", async () => {
    const other = { ...valid.policy, pcr0: "7".repeat(96) };
    expect(await checkReceipt(receipt(), [manifest(1, other)], env())).toMatchObject({ state: "failed", code: "pcr_mismatch" });
    const bad = new Uint8Array(docBytes);
    bad[bad.length - 1] ^= 1;
    const c = await checkReceipt(receipt(), [manifest()], env({ fetchDoc: async () => bad }));
    expect(c).toMatchObject({ state: "failed", code: "receipt_digest_mismatch" });
  });

  it("says what it could not check instead of guessing", async () => {
    expect((await checkReceipt(receipt(), [manifest()], env({ fetchDoc: async () => null }))).state).toBe("unchecked");
    expect((await checkReceipt(receipt(), [manifest()], env({ verify: () => { throw new Error("boom"); } }))).state).toBe("unchecked");
    // A manifest without a policy, or no manifest at all: the document verifies but "which image" is not claimed.
    for (const ms of [[manifest(1, null)], []]) {
      const c = await checkReceipt(receipt(), ms, env());
      expect(c.state).toBe("verified");
      if (c.state === "verified") expect(c.detail.policyChecked).toBe(false);
      expect(c.text).toMatch(/was not checked/);
    }
  });

  it("only uses a manifest published before the receipt", async () => {
    const later = manifest(5, { ...valid.policy, pcr0: "7".repeat(96) });
    expect(policyFor([manifest(1), later], valid.receipt!.model_digest, 2).manifestIndex).toBe(1);
    expect(policyFor([manifest(1), later], valid.receipt!.model_digest, 9).manifestIndex).toBe(5);
    expect(policyFor([later], valid.receipt!.model_digest, 2).found).toBe(false);
  });

  it("is judged when the receipt was made: an old receipt does not fail just because certificates age", async () => {
    // The synthetic leaf lives ten years; a real one lives hours. now = the receipt's own time is what makes both work.
    const c = await checkReceipt(receipt({ ts: iso }), [manifest()], env());
    expect(c.state).toBe("verified");
  });

  it("calls unattested receipts unattested, and malformed aws-nitro claims failed", async () => {
    expect((await checkReceipt(receipt({ mode: "unattested", attestation: null, attestation_ref: undefined }), [], env())).state).toBe("unattested");
    expect(await checkReceipt(receipt({ attestation_ref: "/v1/attestations/sha256:" + "0".repeat(64) }), [manifest()], env())).toMatchObject({ state: "failed" });
    expect(await checkReceipt(receipt({ attestation: null }), [manifest()], env())).toMatchObject({ state: "failed" });
    expect(tally([{ state: "unattested", text: "" }, { state: "failed", text: "" }])).toEqual({ verified: 0, failed: 1, unattested: 1, unchecked: 0 });
  });
});
