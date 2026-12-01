/**
 * A wallet made in the browser, for an applicant who has none. The recovery phrase and key are made
 * here and shown once; they are never sent to any Glassbox service, only the address is. Standard
 * ME account (docs.mec.me, "Account Details"): BIP39 phrase, BIP44 path m/44'/118'/0'/0/<index>,
 * secp256k1, address = bech32("me", ripemd160(sha256(compressed public key))).
 *
 * The same phrase restores the same address in any wallet that follows that standard. ME Pass is
 * the official wallet; whether it derives index 0 this way has not been checked against the app.
 */
import { ripemd160 } from "@noble/hashes/ripemd160";
import { sha256 } from "@noble/hashes/sha256";
import { bech32 } from "@scure/base";
import { HDKey } from "@scure/bip32";
import { generateMnemonic, mnemonicToSeedSync, validateMnemonic } from "@scure/bip39";
import { wordlist } from "@scure/bip39/wordlists/english";

export const ME_PREFIX = "me";

/** Where to get the official wallet; used as a link, not as an integration. */
export const ME_PASS_URL = "https://www.mec.me/en-US/me-pass";

export function newRecoveryPhrase(): string {
  return generateMnemonic(wordlist, 128); // 12 words, as the ME docs recommend for regular users
}

export function isRecoveryPhrase(phrase: string): boolean {
  return validateMnemonic(phrase.trim().split(/\s+/).join(" "), wordlist);
}

/** The ME address for a recovery phrase at an account index. Throws on an invalid phrase. */
export function addressFromPhrase(phrase: string, index = 0): string {
  const clean = phrase.trim().split(/\s+/).join(" ");
  if (!validateMnemonic(clean, wordlist)) throw new Error("not a valid recovery phrase");
  const key = HDKey.fromMasterSeed(mnemonicToSeedSync(clean)).derive(`m/44'/118'/0'/0/${index}`);
  if (!key.publicKey) throw new Error("could not derive a key");
  return bech32.encode(ME_PREFIX, bech32.toWords(ripemd160(sha256(key.publicKey))));
}
