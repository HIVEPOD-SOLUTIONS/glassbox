import { sha256 } from "@noble/hashes/sha256";
import { bytesToHex } from "@noble/hashes/utils";
import { describe, expect, it } from "vitest";
import { BUILTIN_READER_DIGEST, BUILTIN_READER_LABEL } from "./builtin-reader";

describe("the built-in reader's digest", () => {
  it("is the sha256 of its label, as the Python side computes it", () => {
    expect(BUILTIN_READER_DIGEST).toBe("sha256:" + bytesToHex(sha256(new TextEncoder().encode(BUILTIN_READER_LABEL))));
  });
});
