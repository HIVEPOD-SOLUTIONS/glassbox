"use client";

// Browser side of passkey sign-in and enrollment. The ceremonies run against the web app's own
// /api/passkeys routes (which talk to the API); nothing here ever sees a session id, because the
// server keeps it in an httpOnly cookie.
import { ApiError } from "./api";

export type AuthConfig = { mode: "token" | "passkey" | "both"; passkey: boolean; token: boolean };

export function passkeysSupported(): boolean {
  return typeof window !== "undefined" && !!window.PublicKeyCredential && !!navigator.credentials;
}

export function b64uToBytes(s: string): Uint8Array<ArrayBuffer> {
  const pad = "=".repeat((4 - (s.length % 4)) % 4);
  const bin = atob(s.replace(/-/g, "+").replace(/_/g, "/") + pad);
  const out = new Uint8Array(new ArrayBuffer(bin.length));
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

export function bytesToB64u(buf: ArrayBuffer | Uint8Array): string {
  const b = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
  let s = "";
  for (const x of b) s += String.fromCharCode(x);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

type Descriptor = { id: string; type: "public-key"; transports?: AuthenticatorTransport[] };
const descriptors = (list?: Descriptor[]) => list?.map((d) => ({ ...d, id: b64uToBytes(d.id) }));

async function post<T>(path: string, body: unknown): Promise<T> {
  const res = await fetch(`/api/passkeys/${path}`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body ?? {}) });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(sentence(data.error) ?? `Request failed (${res.status})`, res.status);
  return data as T;
}

/** The API's messages are lower case fragments; show them as sentences. */
export function sentence(msg?: string): string | undefined {
  if (!msg) return undefined;
  const t = msg.charAt(0).toUpperCase() + msg.slice(1);
  return /[.!?]$/.test(t) ? t : t + ".";
}

export async function fetchAuthConfig(): Promise<AuthConfig | null> {
  try {
    const res = await fetch("/api/passkeys/config", { cache: "no-store" });
    return res.ok ? ((await res.json()) as AuthConfig) : null;
  } catch {
    return null;
  }
}

/** Turns what the browser throws into a sentence for a person. */
export function explainCeremonyError(e: unknown, doing: "sign in" | "register"): string {
  if (e instanceof ApiError) return e.message;
  const name = (e as { name?: string })?.name;
  if (name === "NotAllowedError") return doing === "sign in" ? "The passkey prompt was cancelled or timed out. Try again when you are ready." : "The passkey prompt was cancelled or timed out. Press the button to try again.";
  if (name === "InvalidStateError") return "This device already has a passkey for your account. Use a different device, or sign in with the one you have.";
  if (name === "SecurityError") return "This browser will not use a passkey on this address. Open the site by its usual address and try again.";
  if (name === "NotSupportedError") return "This device cannot make a passkey that checks it is you. Try another device or a security key with a PIN.";
  return "Something went wrong with the passkey. Try again, or ask an admin for help.";
}

export type SignedIn = { id: string; display_name: string; role: string; signing_did: string };

/** Discoverable sign-in: the device offers the passkeys it holds for this site, no staff id needed. */
export async function signInWithPasskey(): Promise<SignedIn> {
  const begin = await post<{ challenge_id: string; options: { publicKey: Record<string, unknown> } }>("login/begin", {});
  const pk = begin.options.publicKey as { challenge: string; allowCredentials?: Descriptor[] } & Record<string, unknown>;
  const cred = (await navigator.credentials.get({
    publicKey: { ...pk, challenge: b64uToBytes(pk.challenge), allowCredentials: descriptors(pk.allowCredentials) } as unknown as PublicKeyCredentialRequestOptions,
  })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was chosen.");
  const r = cred.response as AuthenticatorAssertionResponse;
  return post<SignedIn>("login/finish", {
    challenge_id: begin.challenge_id,
    credential: {
      id: cred.id,
      rawId: bytesToB64u(cred.rawId),
      type: cred.type,
      authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
      clientExtensionResults: cred.getClientExtensionResults(),
      response: {
        clientDataJSON: bytesToB64u(r.clientDataJSON),
        authenticatorData: bytesToB64u(r.authenticatorData),
        signature: bytesToB64u(r.signature),
        userHandle: r.userHandle ? bytesToB64u(r.userHandle) : undefined,
      },
    },
  });
}

/** Registers a passkey with an enrollment token from an admin's link. Returns who it was made for. */
export async function registerPasskey(token: string, name: string): Promise<{ display_name: string }> {
  const begin = await post<{ challenge_id: string; display_name: string; options: { publicKey: Record<string, unknown> } }>("enroll/begin", { token });
  const pk = begin.options.publicKey as { challenge: string; user: { id: string }; excludeCredentials?: Descriptor[] } & Record<string, unknown>;
  const cred = (await navigator.credentials.create({
    publicKey: { ...pk, challenge: b64uToBytes(pk.challenge), user: { ...pk.user, id: b64uToBytes(pk.user.id) }, excludeCredentials: descriptors(pk.excludeCredentials) } as unknown as PublicKeyCredentialCreationOptions,
  })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was created.");
  const r = cred.response as AuthenticatorAttestationResponse;
  await post("enroll/finish", {
    challenge_id: begin.challenge_id,
    name,
    credential: {
      id: cred.id,
      rawId: bytesToB64u(cred.rawId),
      type: cred.type,
      authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
      clientExtensionResults: cred.getClientExtensionResults(),
      response: {
        clientDataJSON: bytesToB64u(r.clientDataJSON),
        attestationObject: bytesToB64u(r.attestationObject),
        transports: r.getTransports?.() ?? [],
      },
    },
  });
  return { display_name: begin.display_name };
}
