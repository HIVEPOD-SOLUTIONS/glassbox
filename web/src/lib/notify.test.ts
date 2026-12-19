import { afterEach, describe, expect, it, vi } from "vitest";
import { applicantTransport, donorTransport, staffTransport, validEmail, validPhone } from "./notify";
import { urlBase64ToUint8Array } from "./push";

const state = { kind: "staff", push_key: "", channels: {}, events: [] };

function mockFetch() {
  const f = vi.fn(async () => new Response(JSON.stringify(state), { status: 200 }));
  vi.stubGlobal("fetch", f);
  return f;
}
afterEach(() => vi.unstubAllGlobals());

describe("urlBase64ToUint8Array", () => {
  it("decodes base64url without padding", () => {
    expect(Array.from(urlBase64ToUint8Array("-_8"))).toEqual([251, 255]);
    expect(Array.from(urlBase64ToUint8Array("AQID"))).toEqual([1, 2, 3]);
    expect(urlBase64ToUint8Array("").length).toBe(0);
  });
});

describe("contact validation", () => {
  it("accepts international phone numbers only", () => {
    expect(validPhone("+254700000000")).toBe(true);
    expect(validPhone(" +254700000000 ")).toBe(true);
    for (const bad of ["0700000000", "+0254700000", "+25470", "+2547000000000000", "+254 700 000 000", ""]) expect(validPhone(bad), bad).toBe(false);
  });
  it("accepts one plain email address", () => {
    expect(validEmail("a@b.org")).toBe(true);
    for (const bad of ["a@b", "a b@c.org", "a@b.org, c@d.org", "<a@b.org>", ""]) expect(validEmail(bad), bad).toBe(false);
  });
});

describe("transports", () => {
  it("staff go through the staff proxy", async () => {
    const f = mockFetch();
    const t = staffTransport();
    await t.get();
    await t.set({ events: { x: false } });
    await t.push({ endpoint: "e", keys: { p256dh: "p", auth: "a" } });
    await t.unpush("e");
    const calls = f.mock.calls as unknown as [string, RequestInit][];
    expect(calls.map((c) => [c[0], c[1].method])).toEqual([
      ["/api/staff/v1/me/notify", "GET"],
      ["/api/staff/v1/me/notify", "POST"],
      ["/api/staff/v1/me/notify/push", "POST"],
      ["/api/staff/v1/me/notify/push/remove", "POST"],
    ]);
    expect(JSON.parse(calls[1][1].body as string)).toEqual({ events: { x: false } });
    expect(JSON.parse(calls[3][1].body as string)).toEqual({ endpoint: "e" });
  });

  it("donors go through the donor proxy", async () => {
    const f = mockFetch();
    const t = donorTransport();
    await t.get();
    await t.set({ phone: "" });
    await t.unpush("e");
    const calls = f.mock.calls as unknown as [string, RequestInit][];
    expect(calls.map((c) => [c[0], c[1].method])).toEqual([
      ["/api/donor/notify", "GET"],
      ["/api/donor/notify", "POST"],
      ["/api/donor/notify/push/remove", "POST"],
    ]);
    expect(JSON.parse(calls[1][1].body as string)).toEqual({ phone: "" });
  });

  it("applicants send their access code and encode the case id", async () => {
    const f = mockFetch();
    const t = applicantTransport("case_a/b", "acc_secret");
    await t.get();
    await t.set({ channels: { sms: true } });
    await t.push({ endpoint: "e", keys: { p256dh: "p", auth: "a" } });
    const calls = f.mock.calls as unknown as [string, RequestInit][];
    expect(calls[0][0]).toMatch(/\/v1\/applications\/case_a%2Fb\/notify$/);
    expect(calls[0][1].method).toBeUndefined();
    expect((calls[0][1].headers as Record<string, string>)["X-Access-Token"]).toBe("acc_secret");
    expect(calls[1][0]).toMatch(/\/notify$/);
    expect(calls[1][1].method).toBe("POST");
    expect((calls[1][1].headers as Record<string, string>)["X-Access-Token"]).toBe("acc_secret");
    expect(calls[2][0]).toMatch(/\/notify\/push$/);
  });

  it("shows the API's message when it refuses", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "add a phone number first" }), { status: 409 })));
    await expect(donorTransport().set({ channels: { sms: true } })).rejects.toThrow("Add a phone number first.");
  });
});
