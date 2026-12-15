import { canonical } from "./canon";
import { b64uToBytes, bytesToB64u } from "./staff-passkeys";

// PKCS#8 prefix for an Ed25519 private key; the 32-byte seed follows it.
const PKCS8 = Uint8Array.from([0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x04, 0x22, 0x04, 0x20]);

/**
 * Signs a log record in the browser with an Ed25519 seed the person pastes in. The seed stays in
 * memory and is never sent anywhere; only the signature is. A passkey does the same without a seed
 * (signRecordWithPasskey); this is for people whose key is an Ed25519 seed.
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

/** A passkey of the signed-in person that can sign records, from GET /v1/me/signing-keys. */
export type SigningKey = { credential_id: string; name: string; did: string };

/** The challenge a passkey signs for a record: base64url of SHA-256 of the record's signing bytes. */
export async function passkeyChallenge(signingBytes: string): Promise<Uint8Array<ArrayBuffer>> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(signingBytes)));
}

const b64 = (b: ArrayBuffer | Uint8Array) => btoa(String.fromCharCode(...new Uint8Array(b instanceof Uint8Array ? b : new Uint8Array(b))));

/**
 * Signs a log record with one of the person's own passkeys: the device asks for a fingerprint, face
 * or PIN, and the assertion over the record's hash becomes the signature. The record is signed as the
 * passkey's did:key. The private key never leaves the authenticator and nothing is pasted.
 * Format: lib/webauthnsig.go.
 */
export async function signRecordWithPasskey<T extends { sig?: string; signer?: string }>(
  record: Omit<T, "sig" | "signer">,
  key: SigningKey,
): Promise<T> {
  const unsigned = { ...record, signer: key.did };
  const challenge = await passkeyChallenge(await canonical(unsigned));
  const cred = (await navigator.credentials.get({
    publicKey: {
      challenge,
      allowCredentials: [{ type: "public-key", id: b64uToBytes(key.credential_id) }],
      userVerification: "required",
      timeout: 120_000,
    },
  })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was used.");
  const r = cred.response as AuthenticatorAssertionResponse;
  if (bytesToB64u(cred.rawId) !== key.credential_id) throw new Error("A different passkey answered than the one you chose.");
  const packed = JSON.stringify({ a: b64(r.authenticatorData), c: b64(r.clientDataJSON), s: b64(r.signature) });
  return { ...unsigned, sig: "webauthn-es256:" + btoa(packed) } as unknown as T;
}
