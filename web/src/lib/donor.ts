"use client";

// Browser side of donor accounts: passkey sign-up and sign-in, recovery, the email codes, and paying from the account's wallet. Everything goes
// to this app's own /api/donor routes, which keep the session in an httpOnly cookie; nothing here ever sees a session id or a key.
import { ApiError } from "./api";
import { b64uToBytes, bytesToB64u, sentence } from "./staff-passkeys";

export type DonorConfig = { enabled: boolean; email_codes?: boolean; email_signup?: boolean; email_programs?: string[] };

export type Wallet = {
  address: string;
  denom?: string;
  balance_units?: string;
  balance_usd?: string;
  units_per_cent?: string;
  fee_units?: string;
  /** Set when the treasury holds a stablecoin: the token contract, and the separate native coin that pays network fees. */
  token?: string;
  fee_denom?: string;
  fee_balance_units?: string;
  /** "grant" or "drip" when the charity covers this wallet's network fee, and whether a grant can pay one now. */
  fee_sponsored?: "grant" | "drip";
  fee_granted?: boolean;
  balance_error?: string;
};

export type DonorMe = {
  id: string;
  display_name: string;
  signed_in_with: "passkey" | "email" | "recovery";
  passkeys: number;
  has_recovery_code: boolean;
  email: string | null;
  email_verified: boolean;
  wallet: Wallet;
  email_codes: { available: boolean; programs: string[] };
  /** Email notices the donor can ask for; they go only to a verified address. */
  notices?: { available: boolean; receipt: boolean; used: boolean };
};

export type DonorGift = { donation_id: string; program: string; amount: string; currency: string; at: string; tx_hash?: string; tracking_token?: string };
export type PendingPayment = { id: string; program: string; amount: string; status: string; at: string; tx_hash?: string };
export type PasskeyRow = { id: string; name: string; created_at: string; last_used_at: string | null };

export type PayResult = {
  status: "recorded" | "sent";
  donation_id?: string;
  tracking_token?: string;
  tx_hash: string;
  program: string;
  amount_usd: string;
  message?: string;
};

export type PayBegin =
  | { method: "passkey"; challenge_id: string; amount_usd: string; program: string; options: { publicKey: Record<string, unknown> } }
  | { method: "email"; challenge_id: string; amount_usd: string; program: string };

type Descriptor = { id: string; type: "public-key"; transports?: AuthenticatorTransport[] };
const descriptors = (list?: Descriptor[]) => list?.map((d) => ({ ...d, id: b64uToBytes(d.id) }));

export type RampConfig = {
  enabled: boolean;
  mode?: "float" | "provider";
  sandbox?: boolean;
  currencies?: { code: string; rate: string; as_of: string; minor_digits: number; stale: boolean }[];
  buy_spread_bps?: number;
  sell_spread_bps?: number;
  min_usd?: number;
  max_usd?: number;
  donor_daily_usd?: number;
  sell_url?: string;
  /** What is converted: MEC, or the stablecoin the treasury holds. */
  asset?: string;
};
export type RampQuote = { kind: "topup" | "cashout"; usd: string; currency: string; local_amount: string; units: string; denom: string; rate: string; spread_bps: number; sandbox: boolean };
export type RampOrder = {
  id: string;
  kind: "topup" | "cashout";
  status: string;
  currency: string;
  local_amount: string;
  usd: string;
  units: string;
  phone_last4: string;
  sandbox: boolean;
  can_simulate: boolean;
  expires_at?: string;
  created_at: string;
  events: { kind: string; detail: string; at: string }[];
};
export type RampTopUp = RampOrder | { mode: "provider"; checkout_url: string; address: string; note: string };

/** The error body of a short-balance answer carries where to send money; keep it for the page. */
export class ShortBalance extends ApiError {
  constructor(
    message: string,
    public detail: {
      address: string;
      shortfall_units: string;
      needed_units: string;
      balance_units: string;
      denom: string;
      fee_denom?: string;
      fee_shortfall_units?: string;
      fee_balance_units?: string;
    },
  ) {
    super(message, 409);
  }
}

export async function call<T>(method: "GET" | "POST", path: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(`/api/donor/${path}`, {
      method,
      cache: "no-store",
      headers: method === "POST" ? { "Content-Type": "application/json" } : undefined,
      body: method === "POST" ? JSON.stringify(body ?? {}) : undefined,
    });
  } catch {
    throw new ApiError("Could not reach the Glassbox service. Please try again.", 0);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    if (res.status === 409 && data.shortfall_units) throw new ShortBalance(sentence(data.error) ?? "Your wallet needs more funds.", data);
    throw new ApiError(sentence(data.error) ?? `Request failed (${res.status})`, res.status);
  }
  return data as T;
}

export function passkeysSupported(): boolean {
  return typeof window !== "undefined" && !!window.PublicKeyCredential && !!navigator.credentials;
}

/** Turns what the browser throws into a sentence for a person. */
export function explain(e: unknown): string {
  if (e instanceof ApiError) return e.message;
  const name = (e as { name?: string })?.name;
  if (name === "NotAllowedError") return "The passkey prompt was cancelled or timed out. Try again when you are ready.";
  if (name === "InvalidStateError") return "This device already has a passkey for this account. Sign in with it instead.";
  if (name === "SecurityError") return "This browser will not use a passkey on this address. Open the site by its usual address and try again.";
  if (name === "NotSupportedError") return "This device cannot make a passkey that checks it is you. Try another device or a security key with a PIN.";
  return (e as Error)?.message || "Something went wrong. Try again.";
}

async function makeCredential(options: { publicKey: Record<string, unknown> }, name: string) {
  const pk = options.publicKey as { challenge: string; user: { id: string }; excludeCredentials?: Descriptor[] } & Record<string, unknown>;
  const cred = (await navigator.credentials.create({
    publicKey: { ...pk, challenge: b64uToBytes(pk.challenge), user: { ...pk.user, id: b64uToBytes(pk.user.id) }, excludeCredentials: descriptors(pk.excludeCredentials) } as unknown as PublicKeyCredentialCreationOptions,
  })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was created.");
  const r = cred.response as AuthenticatorAttestationResponse;
  return {
    name,
    credential: {
      id: cred.id,
      rawId: bytesToB64u(cred.rawId),
      type: cred.type,
      authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
      clientExtensionResults: cred.getClientExtensionResults(),
      response: { clientDataJSON: bytesToB64u(r.clientDataJSON), attestationObject: bytesToB64u(r.attestationObject), transports: r.getTransports?.() ?? [] },
    },
  };
}

async function getAssertion(options: { publicKey: Record<string, unknown> }) {
  const pk = options.publicKey as { challenge: string; allowCredentials?: Descriptor[] } & Record<string, unknown>;
  const cred = (await navigator.credentials.get({
    publicKey: { ...pk, challenge: b64uToBytes(pk.challenge), allowCredentials: descriptors(pk.allowCredentials) } as unknown as PublicKeyCredentialRequestOptions,
  })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was chosen.");
  const r = cred.response as AuthenticatorAssertionResponse;
  return {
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
  };
}

type Begin = { challenge_id: string; options: { publicKey: Record<string, unknown> } };
type Opened = { donor_id: string; display_name?: string; recovery_code?: string };

export const donor = {
  config: () => call<DonorConfig>("GET", "config"),
  me: () => call<DonorMe>("GET", "me"),
  gifts: () => call<{ gifts: DonorGift[]; pending: PendingPayment[] }>("GET", "gifts"),
  setNotices: (body: { receipt?: boolean; used?: boolean }) => call<{ receipt: boolean; used: boolean }>("POST", "notifications", body),
  claim: (tracking_token: string) => call<{ ok: boolean }>("POST", "claim", { tracking_token }),
  logout: () => call<{ ok: boolean }>("POST", "logout"),

  /** A new account with a passkey. The recovery code comes back once; the caller must show it. */
  async signUp(displayName: string, passkeyName: string): Promise<Opened> {
    const b = await call<Begin>("POST", "register/begin", { display_name: displayName });
    const made = await makeCredential(b.options, passkeyName);
    return call<Opened>("POST", "register/finish", { challenge_id: b.challenge_id, ...made });
  },
  async signIn(): Promise<Opened> {
    const b = await call<Begin>("POST", "login/begin", {});
    return call<Opened>("POST", "login/finish", { challenge_id: b.challenge_id, credential: await getAssertion(b.options) });
  },

  passkeys: () => call<PasskeyRow[]>("GET", "passkeys"),
  async addPasskey(name: string) {
    const b = await call<Begin>("POST", "passkeys/begin", {});
    return call<{ name: string }>("POST", "passkeys/finish", { challenge_id: b.challenge_id, ...(await makeCredential(b.options, name)) });
  },
  removePasskey: (id: string) => call<{ ok: boolean }>("POST", `passkeys/${encodeURIComponent(id)}/revoke`),
  newRecoveryCode: () => call<{ recovery_code: string }>("POST", "recovery-code"),

  /** Recovery: a new passkey, opened with the recovery code or with a gift's payment reference and amount. */
  async recoverWithCode(code: string, passkeyName: string): Promise<Opened> {
    const b = await call<Begin>("POST", "recover/code/begin", { code });
    return call<Opened>("POST", "recover/finish", { challenge_id: b.challenge_id, ...(await makeCredential(b.options, passkeyName)) });
  },
  async recoverWithPayment(paymentRef: string, amount: number, passkeyName: string): Promise<Opened> {
    const b = await call<Begin>("POST", "recover/payment/begin", { payment_ref: paymentRef, amount });
    return call<Opened>("POST", "recover/finish", { challenge_id: b.challenge_id, ...(await makeCredential(b.options, passkeyName)) });
  },

  emailSignInStart: (email: string) => call<{ ok: boolean }>("POST", "email/signin/start", { email }),
  emailSignInFinish: (email: string, code: string) => call<Opened>("POST", "email/signin/finish", { email, code }),
  emailSignUpStart: (email: string, display_name: string) => call<{ ok: boolean }>("POST", "email/signup/start", { email, display_name }),
  emailSignUpFinish: (email: string, code: string) => call<Opened>("POST", "email/signup/finish", { email, code }),
  emailStart: (email: string) => call<{ ok: boolean }>("POST", "email/start", { email }),
  emailVerify: (code: string) => call<{ email: string; verified: boolean }>("POST", "email/verify", { code }),
  emailRemove: () => call<{ ok: boolean }>("POST", "email/remove"),

  /** Asks to pay; the account's passkey (or, where allowed, an email code) approves it. */
  payBegin: (program: string, amount: number) => call<PayBegin>("POST", "pay/begin", { program, amount }),
  async payWithPasskey(b: Extract<PayBegin, { method: "passkey" }>): Promise<PayResult> {
    return call<PayResult>("POST", "pay/finish", { challenge_id: b.challenge_id, credential: await getAssertion(b.options) });
  },
  payWithCode: (challengeId: string, code: string) => call<PayResult>("POST", "pay/finish", { challenge_id: challengeId, code }),

  rampConfig: () => call<RampConfig>("GET", "ramp/config"),
  rampQuote: (kind: "topup" | "cashout", usd: number, currency: string) => call<RampQuote>("POST", "ramp/quote", { kind, usd, currency }),
  rampTopUp: (usd: number, currency: string, phone: string) => call<RampTopUp>("POST", "ramp/topup", { usd, currency, phone }),
  rampOrders: () => call<RampOrder[]>("GET", "ramp/orders"),
  rampOrder: (id: string) => call<RampOrder>("GET", `ramp/orders/${encodeURIComponent(id)}`),
  rampSimulate: (id: string) => call<RampOrder>("POST", `ramp/orders/${encodeURIComponent(id)}/simulate`),
  /** Cashing out: the account's passkey approves it, the MEC goes to the charity's reserve and the mobile money comes back. */
  async rampCashOut(usd: number, currency: string, phone: string): Promise<RampOrder> {
    const b = await call<{ challenge_id: string; options: { publicKey: Record<string, unknown> } }>("POST", "ramp/cashout/begin", { usd, currency, phone });
    return call<RampOrder>("POST", "ramp/cashout/finish", { challenge_id: b.challenge_id, credential: await getAssertion(b.options) });
  },

  /** A lost link for a gift made without an account: the payment's reference and amount get a new one. */
  recoverLink: (paymentRef: string, amount: number) => call<{ donation_id: string; tracking_token: string }>("POST", "recover-link", { payment_ref: paymentRef, amount }),
};

/** The absolute address of a gift's tracking page. */
export function trackingUrl(token: string): string {
  return `${window.location.origin}/track/${token}`;
}
