import { describe, expect, it } from "vitest";
import { b64uToBytes, bytesToB64u, sentence } from "./staff-passkeys";

describe("passkey helpers", () => {
  it("round-trips base64url, including bytes that need padding and url-unsafe characters", () => {
    for (const bytes of [new Uint8Array([]), new Uint8Array([251]), new Uint8Array([251, 255]), Uint8Array.from({ length: 70 }, (_, i) => (i * 37) % 256)]) {
      const s = bytesToB64u(bytes);
      expect(s).not.toMatch(/[+/=]/);
      expect(Array.from(b64uToBytes(s))).toEqual(Array.from(bytes));
    }
    expect(bytesToB64u(new Uint8Array([251, 255]))).toBe("-_8");
  });

  it("turns the API's lower case fragments into sentences", () => {
    expect(sentence("that passkey was not accepted")).toBe("That passkey was not accepted.");
    expect(sentence("Already a sentence.")).toBe("Already a sentence.");
    expect(sentence(undefined)).toBeUndefined();
  });
});
