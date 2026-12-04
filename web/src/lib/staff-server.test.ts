import { describe, expect, it } from "vitest";
import { cookieSecure } from "./staff-server";

describe("cookieSecure", () => {
  it("is on in production by default", () => {
    expect(cookieSecure({ NODE_ENV: "production" })).toBe(true);
  });
  it("is off outside production", () => {
    expect(cookieSecure({ NODE_ENV: "development" })).toBe(false);
    expect(cookieSecure({})).toBe(false);
  });
  it("is turned off in production only by STAFF_COOKIE_SECURE=0", () => {
    expect(cookieSecure({ NODE_ENV: "production", STAFF_COOKIE_SECURE: "0" })).toBe(false);
    for (const v of ["1", "", "false", "no", "off"]) {
      expect(cookieSecure({ NODE_ENV: "production", STAFF_COOKIE_SECURE: v })).toBe(true);
    }
  });
});
