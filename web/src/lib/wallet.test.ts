import { describe, expect, it } from "vitest";
import { addressFromPhrase, isRecoveryPhrase, newRecoveryPhrase } from "./wallet";

const ABANDON = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about";

// The same table as walletVectors in lib/chain/wallet_vector_test.go, which derives them with an
// independent implementation (btcutil hdkeychain). The first is the well-known Cosmos test phrase:
// its address data part, 9rl4cm2h..., is the one every Cosmos-SDK wallet shows for it.
const VECTORS: [string, number, string][] = [
  [ABANDON, 0, "me19rl4cm2hmr8afy4kldpxz3fka4jguq0a0nq5az"],
  [ABANDON, 1, "me1jrkmdcwgq94uaamx6zax2luewlhf7u4k0ttc54"],
  ["legal winner thank year wave sausage worth useful legal winner thank yellow", 0, "me1avgyh77ycn997ja45q5q8ss8y9mr424jnf06hk"],
];

describe("wallet", () => {
  it.each(VECTORS)("derives the standard ME address (%#)", (phrase, index, address) => {
    expect(addressFromPhrase(phrase, index)).toBe(address);
  });

  it("ignores spacing and case of whitespace in a pasted phrase", () => {
    expect(addressFromPhrase(`  ${ABANDON.replace(/ /g, "\n")}  `)).toBe(VECTORS[0][2]);
  });

  it("makes 12-word phrases that are valid, different each time, and give a valid address", () => {
    const a = newRecoveryPhrase();
    const b = newRecoveryPhrase();
    expect(a.split(" ")).toHaveLength(12);
    expect(isRecoveryPhrase(a)).toBe(true);
    expect(a).not.toBe(b);
    expect(addressFromPhrase(a)).toMatch(/^me1[a-z0-9]{38}$/);
  });

  it("refuses a phrase with a wrong word or checksum", () => {
    expect(isRecoveryPhrase(ABANDON.replace("about", "abandon"))).toBe(false);
    expect(isRecoveryPhrase("not a phrase")).toBe(false);
    expect(() => addressFromPhrase("not a phrase")).toThrow();
  });
});
