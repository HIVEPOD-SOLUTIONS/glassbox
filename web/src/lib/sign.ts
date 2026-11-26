import { canonical } from "./canon";

// PKCS#8 prefix for an Ed25519 private key; the 32-byte seed follows it.
const PKCS8 = Uint8Array.from([0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x04, 0x22, 0x04, 0x20]);

/**
 * Signs a log record in the browser with an Ed25519 seed the person pastes in. The seed stays in
 * memory and is never sent anywhere; only the signature is. Passkeys and hardware keys replace this.
 */
export async function signRecord<T extends { sig?: string }>(record: Omit<T, "sig">, seedB64: string): Promise<T> {
  const seed = Uint8Array.from(atob(seedB64.trim()), (c) => c.charCodeAt(0));
  if (seed.length !== 32) throw new Error("A signing seed is 32 bytes, base64 encoded.");
  const pkcs8 = new Uint8Array(PKCS8.length + 32);
  pkcs8.set(PKCS8);
  pkcs8.set(seed, PKCS8.length);
  const key = await crypto.subtle.importKey("pkcs8", pkcs8, { name: "Ed25519" }, false, ["sign"]);
  const sig = new Uint8Array(await crypto.subtle.sign("Ed25519", key, new TextEncoder().encode(await canonical(record))));
  return { ...record, sig: "ed25519:" + btoa(String.fromCharCode(...sig)) } as T;
}
