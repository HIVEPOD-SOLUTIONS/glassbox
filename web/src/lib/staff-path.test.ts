import { describe, expect, it } from "vitest";
import { staffPathSegmentsSafe } from "./staff-path";

describe("staff proxy path segments", () => {
  it("accepts ordinary segments", () => {
    expect(staffPathSegmentsSafe(["v1", "cases", "case_123", "audit"])).toBe(true);
    expect(staffPathSegmentsSafe(["v1", "a-b_c.d", "e~f"])).toBe(true);
  });

  it("rejects a segment that could change the upstream path", () => {
    for (const bad of ["a/b", "..\\x", "a\\b", "50%", "%2e%2e", "a?b=1", "a#b", "a\u0000b", "a\nb", "a\rb", "a\tb", "a\u007fb", "/"]) {
      expect(staffPathSegmentsSafe(["v1", bad]), JSON.stringify(bad)).toBe(false);
    }
    expect(staffPathSegmentsSafe(["v1", "ok", "x/../admin"])).toBe(false);
  });
});
