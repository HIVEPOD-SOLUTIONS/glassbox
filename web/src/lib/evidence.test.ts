import { afterEach, describe, expect, it, vi } from "vitest";
import { addEvidence, bytesToBase64, evidenceFileProblem, evidencePath, removeEvidence, listEvidence, ApiError, EVIDENCE_MAX_BYTES } from "./api";
import { formatBytes } from "./format";

afterEach(() => vi.unstubAllGlobals());

describe("bytesToBase64", () => {
  it("matches standard base64 for a small file", () => {
    expect(bytesToBase64(new TextEncoder().encode("lease"))).toBe("bGVhc2U=");
    expect(bytesToBase64(new Uint8Array([251, 255]))).toBe("+/8=");
    expect(bytesToBase64(new Uint8Array())).toBe("");
  });
  it("handles input larger than one slice", () => {
    const big = new Uint8Array(0x8000 * 2 + 5).map((_, i) => i % 256);
    expect(Buffer.from(bytesToBase64(big), "base64").equals(Buffer.from(big))).toBe(true);
  });
});

describe("evidenceFileProblem", () => {
  it("accepts pdf, png and jpeg in any case", () => {
    for (const n of ["a.pdf", "b.PNG", "c.jpg", "d.JPEG"]) expect(evidenceFileProblem({ name: n, size: 10 })).toBe("");
  });
  it("refuses other types, empty and oversized files", () => {
    expect(evidenceFileProblem({ name: "a.exe", size: 10 })).toMatch(/PDF, PNG or JPEG/);
    expect(evidenceFileProblem({ name: "a.pdf", size: 0 })).toMatch(/empty/);
    expect(evidenceFileProblem({ name: "a.pdf", size: EVIDENCE_MAX_BYTES + 1 })).toMatch(/5 MB/);
    expect(evidenceFileProblem({ name: "a.pdf", size: EVIDENCE_MAX_BYTES })).toBe("");
  });
});

describe("evidence calls", () => {
  function mock(status = 200, body: unknown = { items: [] }) {
    const f = vi.fn(async () => new Response(JSON.stringify(body), { status }));
    vi.stubGlobal("fetch", f);
    return f;
  }
  it("builds paths", () => {
    expect(evidencePath("case_1")).toBe("/v1/applications/case_1/evidence");
    expect(evidencePath("case_1", "ev 1", "remove")).toBe("/v1/applications/case_1/evidence/ev%201/remove");
  });
  it("lists with the access code", async () => {
    const f = mock();
    await listEvidence("case_1", "acc_x");
    const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toMatch(/\/v1\/applications\/case_1\/evidence$/);
    expect(init.headers).toEqual({ "X-Access-Token": "acc_x" });
  });
  it("posts the file as base64 and surfaces API errors", async () => {
    const f = mock(201, { id: "e1", name: "lease.pdf", content_type: "application/pdf", size: 3 });
    await addEvidence("case_1", "acc_x", new File([new Uint8Array([1, 2, 3])], "lease.pdf"));
    const [, init] = f.mock.calls[0] as unknown as [string, RequestInit];
    expect(init.method).toBe("POST");
    expect(JSON.parse(init.body as string)).toEqual({ name: "lease.pdf", data: "AQID" });
    mock(409, { error: "Limit reached" });
    await expect(addEvidence("case_1", "acc_x", new File([new Uint8Array([1])], "a.pdf"))).rejects.toMatchObject({ message: "Limit reached", status: 409 });
  });
  it("rejects a bad file before any request", async () => {
    const f = mock();
    await expect(addEvidence("case_1", "t", new File(["x"], "notes.txt"))).rejects.toBeInstanceOf(ApiError);
    expect(f).not.toHaveBeenCalled();
  });
  it("removes with POST", async () => {
    const f = mock(200, {});
    await removeEvidence("case_1", "acc_x", "e1");
    const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toMatch(/\/evidence\/e1\/remove$/);
    expect(init.method).toBe("POST");
  });
});

describe("formatBytes", () => {
  it("reads naturally", () => {
    expect(formatBytes(500)).toBe("500 B");
    expect(formatBytes(2048)).toBe("2 KB");
    expect(formatBytes(2.5 * 1024 * 1024)).toBe("2.5 MB");
  });
});
