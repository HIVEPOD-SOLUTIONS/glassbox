// Donor accounts in a real browser with a Chrome virtual authenticator, against stubbed account endpoints. The Go tests in services/api run the
// real server (sign-up, sign-in, recovery, email codes, payment approval, the wallet) against a fake chain with a software authenticator; what
// this checks is the page: that a real passkey ceremony produces what the server expects, the recovery code can't be skipped, the wallet's
// address and balance are shown, a payment is one approval, and the tracking link can be copied, downloaded and kept.
import { expect, test } from "@playwright/test";
import type { Page, Route } from "@playwright/test";

test.skip(({ browserName }) => browserName !== "chromium", "WebAuthn virtual authenticators are a Chrome DevTools Protocol feature");

const cors = { "access-control-allow-origin": "*", "access-control-allow-headers": "content-type" };
const ADDRESS = "me1xj0qphv0dpk90yq8sd9azqrq6c8484582ysjvv";
const RECOVERY = "GBX-ABCDE-FGHJK-MNPQR-STVWX";
const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
const b64u = (s: string) => Buffer.from(s).toString("base64url");

async function withAuthenticator(page: Page) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: { protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });
}

/** Stubs the account endpoints. `state` is what the "server" remembers. */
async function stubAccount(page: Page) {
  const state = { signedIn: false, credentialId: "", registered: null as null | Record<string, unknown>, assertion: null as null | Record<string, unknown>, balance: "25.00", emailOn: false, receipt: false, used: false };
  await page.route("**/api/donor/config", (r) => json(r, { enabled: true, email_codes: false }));
  await page.route("**/api/donor/me", (r) =>
    state.signedIn
      ? json(r, {
          id: "dnr_e2e", display_name: "Ada", signed_in_with: "passkey", passkeys: 1, has_recovery_code: true, email: state.emailOn ? "a•••@example.org" : null, email_verified: state.emailOn,
          wallet: { address: ADDRESS, denom: "umec", balance_units: "250000000", balance_usd: state.balance, units_per_cent: "10000", fee_units: "10000" },
          email_codes: { available: state.emailOn, programs: [] },
          notices: { available: state.emailOn, receipt: state.receipt, used: state.used },
        })
      : json(r, { error: "your session has ended; sign in again" }, 401),
  );
  await page.route("**/api/donor/register/begin", (r) =>
    json(r, {
      challenge_id: "dch_reg",
      options: {
        publicKey: {
          challenge: b64u("registration-challenge-0123456789"), rp: { id: "localhost", name: "Glassbox" },
          user: { id: b64u("dnr_e2e"), name: "dnr_e2e", displayName: "Ada" },
          pubKeyCredParams: [{ type: "public-key", alg: -7 }],
          authenticatorSelection: { residentKey: "required", requireResidentKey: true, userVerification: "required" },
          attestation: "none", timeout: 60000,
        },
      },
    }),
  );
  await page.route("**/api/donor/register/finish", (r) => {
    const body = r.request().postDataJSON();
    state.registered = body;
    state.credentialId = body.credential.id;
    state.signedIn = true;
    return json(r, { donor_id: "dnr_e2e", display_name: "Ada", recovery_code: RECOVERY }, 201);
  });
  await page.route("**/api/donor/gifts", (r) => json(r, { gifts: [], pending: [] }));
  await page.route("**/api/donor/notifications", (r) => {
    const b = r.request().postDataJSON() as { receipt?: boolean; used?: boolean };
    if (b.receipt !== undefined) state.receipt = b.receipt;
    if (b.used !== undefined) state.used = b.used;
    return json(r, { receipt: state.receipt, used: state.used });
  });
  await page.route("**/api/donor/passkeys", (r) => json(r, [{ id: "dpk_1", name: "This device", created_at: "2026-12-16T10:00:00Z", last_used_at: null }]));
  await page.route("**/v1/programs", (r) =>
    r.request().method() === "OPTIONS" ? r.fulfill({ status: 204, headers: cors }) : r.fulfill({ headers: cors, contentType: "application/json", body: JSON.stringify([{ id: "emergency-rent", description: "Rent", rule: "emergency-rent@1", human_review_above_usd: 500 }]) }),
  );
  await page.route("**/api/donor/pay/begin", (r) =>
    json(r, {
      method: "passkey", challenge_id: "dch_pay", amount_usd: "10.00", program: "emergency-rent",
      options: { publicKey: { challenge: b64u("payment-challenge-0123456789abc"), rpId: "localhost", allowCredentials: [{ type: "public-key", id: state.credentialId }], userVerification: "required", timeout: 60000 } },
    }),
  );
  await page.route("**/api/donor/pay/finish", (r) => {
    state.assertion = r.request().postDataJSON();
    return json(r, { status: "recorded", donation_id: "don_e2e", tracking_token: "trk_e2e_account_gift", tx_hash: "CD".repeat(32), program: "emergency-rent", amount_usd: "10.00" }, 201);
  });
  return state;
}

test("a donor makes an account with a passkey, must keep the recovery code, sees the wallet and pays with one approval", async ({ page }) => {
  await withAuthenticator(page);
  const state = await stubAccount(page);
  await page.goto("/account");
  await expect(page.getByRole("heading", { name: "Sign in", exact: true })).toBeVisible();

  await page.getByLabel(/A name for yourself/).fill("Ada");
  await page.getByRole("button", { name: "Create an account with a passkey" }).click();

  // The recovery code is shown, and the page will not go on until it is acknowledged.
  await expect(page.getByRole("heading", { name: "Save your recovery code" })).toBeVisible();
  await expect(page.getByRole("textbox", { name: "Recovery code" })).toHaveValue(RECOVERY);
  const go = page.getByRole("button", { name: "Continue to my account" });
  await expect(go).toBeDisabled();
  await page.getByLabel("I have saved my recovery code").check();
  await go.click();

  // What a real browser sent: a resident ES256 passkey, in the shape the server parses.
  const sent = state.registered as { name: string; credential: { id: string; response: { attestationObject: string; clientDataJSON: string } } };
  expect(sent.name).toBe("This device");
  expect(sent.credential.response.attestationObject.length).toBeGreaterThan(50);
  expect(JSON.parse(Buffer.from(sent.credential.response.clientDataJSON, "base64url").toString()).type).toBe("webauthn.create");

  // The wallet: address and balance, without asking for anything.
  await expect(page.getByRole("heading", { name: "Your wallet", exact: true })).toBeVisible();
  await expect(page.getByLabel("Wallet address")).toHaveValue(ADDRESS);
  await expect(page.getByText("$25.00")).toBeVisible();

  // One approval pays; the donor never sees an address.
  await page.getByLabel(/Amount \(US dollars\)/).first().fill("10");
  await page.getByRole("button", { name: /Pay \$10\.00 from my wallet/ }).click();
  await expect(page.getByText(/Paid and recorded: \$10\.00 for emergency-rent/)).toBeVisible();
  const assertion = state.assertion as { challenge_id: string; credential: { response: { authenticatorData: string; signature: string; clientDataJSON: string } } };
  expect(assertion.challenge_id).toBe("dch_pay");
  expect(JSON.parse(Buffer.from(assertion.credential.response.clientDataJSON, "base64url").toString()).type).toBe("webauthn.get");
  expect(assertion.credential.response.signature.length).toBeGreaterThan(40);

  // The link: shown, copied, downloaded as a receipt, and remembered on this device.
  const link = page.getByLabel("Private tracking link");
  await expect(link).toHaveValue(/\/track\/trk_e2e_account_gift$/);
  await expect(page.getByText("This gift is in your account")).toBeVisible();
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Download receipt" }).click();
  const file = await download;
  expect(file.suggestedFilename()).toMatch(/^glassbox-receipt-.*\.txt$/);
  const text = await (await import("node:fs/promises")).readFile((await file.path())!, "utf8");
  expect(text).toContain("/track/trk_e2e_account_gift");
  expect(text).toContain("emergency-rent");
  await page.getByRole("button", { name: "Save on this device" }).click();
  await expect(page.getByRole("button", { name: "Saved on this device" })).toBeVisible();

  await page.goto("/track");
  await expect(page.getByRole("heading", { name: "Saved on this device" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Open" })).toHaveAttribute("href", "/track/trk_e2e_account_gift");
});

test("a shortfall tells the donor where to send money, and nothing else", async ({ page }) => {
  await withAuthenticator(page);
  const state = await stubAccount(page);
  state.signedIn = true;
  await page.route("**/api/donor/pay/begin", (r) =>
    json(r, { error: "your wallet holds 0 umec and this gift needs 10010000 umec", balance_units: "0", needed_units: "10010000", shortfall_units: "10010000", address: ADDRESS, denom: "umec" }, 409),
  );
  await page.goto("/account");
  await page.getByRole("button", { name: /Pay \$10\.00 from my wallet/ }).click();
  await expect(page.getByText(/Send at least\s+10010000 umec more/)).toBeVisible();
  await expect(page.getByLabel("Your wallet address", { exact: true })).toHaveValue(ADDRESS);
});

test("a donor who lost the passkey gets back in with the recovery code and is given a new one", async ({ page }) => {
  await withAuthenticator(page);
  const state = await stubAccount(page);
  let sentCode = "";
  await page.route("**/api/donor/recover/code/begin", (r) => {
    sentCode = r.request().postDataJSON().code;
    return json(r, {
      challenge_id: "dch_rec",
      options: {
        publicKey: {
          challenge: b64u("recovery-challenge-0123456789ab"), rp: { id: "localhost", name: "Glassbox" },
          user: { id: b64u("dnr_e2e"), name: "dnr_e2e", displayName: "Ada" }, pubKeyCredParams: [{ type: "public-key", alg: -7 }],
          authenticatorSelection: { residentKey: "required", requireResidentKey: true, userVerification: "required" }, attestation: "none", timeout: 60000,
        },
      },
    });
  });
  await page.route("**/api/donor/recover/finish", (r) => {
    state.signedIn = true;
    return json(r, { donor_id: "dnr_e2e", recovery_code: "GBX-22222-33333-44444-55555" }, 201);
  });
  await page.goto("/account");
  await page.getByRole("button", { name: "Lost your passkey?" }).click();
  await page.getByRole("textbox", { name: "Recovery code" }).fill("gbx abcde fghjk mnpqr stvwx");
  await page.getByRole("button", { name: "Add a passkey to my account" }).click();
  expect(sentCode).toBe("gbx abcde fghjk mnpqr stvwx");
  await expect(page.getByRole("textbox", { name: "Recovery code" })).toHaveValue("GBX-22222-33333-44444-55555");
  await page.getByLabel("I have saved my recovery code").check();
  await page.getByRole("button", { name: "Continue to my account" }).click();
  await expect(page.getByRole("heading", { name: "Your wallet", exact: true })).toBeVisible();
});

test("a lost tracking link is replaced with the payment reference and the amount", async ({ page }) => {
  let asked: { payment_ref: string; amount: number } | null = null;
  await page.route("**/api/donor/config", (r) => json(r, { enabled: true }));
  await page.route("**/api/donor/me", (r) => json(r, { error: "no" }, 401));
  await page.route("**/api/donor/recover-link", (r) => {
    asked = r.request().postDataJSON();
    return json(r, { donation_id: "don_x", tracking_token: "trk_e2e_replacement" });
  });
  await page.goto("/track");
  await page.getByRole("button", { name: "Lost your link?" }).click();
  await page.getByLabel("Payment reference").fill("AB".repeat(32));
  await page.getByLabel(/Amount \(US dollars\)/).fill("10");
  await page.getByRole("button", { name: "Get a new link" }).click();
  await expect(page.getByLabel("Private tracking link")).toHaveValue(/\/track\/trk_e2e_replacement$/);
  expect(asked).toEqual({ payment_ref: "AB".repeat(32), amount: 10 });
});

test("the Donate page offers the wallet to someone with no account, and says nothing when accounts are off", async ({ page }) => {
  await page.route("**/v1/donations/chain", (route) =>
    route.fulfill({
      headers: cors, contentType: "application/json",
      body: JSON.stringify({ enabled: true, contract: "me1f0tw", denom: "umec", units_per_cent: "10000", chain_id: "mechain_400-1", rest_url: "https://node.test", bech32_prefix: "me", fee_amount: "10000", gas_limit: "400000" }),
    }),
  );
  await page.route("**/api/donor/config", (r) => json(r, { enabled: true }));
  await page.route("**/api/donor/me", (r) => json(r, { error: "no" }, 401));
  await page.goto("/donate");
  await expect(page.getByRole("heading", { name: "Pay from your Glassbox wallet" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Sign in or create an account" })).toHaveAttribute("href", "/account");

  await page.unroute("**/api/donor/config");
  await page.route("**/api/donor/config", (r) => json(r, { enabled: false }));
  await page.reload();
  await expect(page.getByRole("heading", { name: "Give in MEC" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Pay from your Glassbox wallet" })).toHaveCount(0);
});

test("email notices are offered only with a verified address, and each switch is saved on its own", async ({ page }) => {
  const state = await stubAccount(page);
  state.signedIn = true;
  await page.goto("/account");
  await expect(page.getByRole("heading", { name: "How you sign in" })).toBeVisible();
  // No verified address: nothing to switch on.
  await expect(page.getByRole("heading", { name: "Email notices" })).toHaveCount(0);

  state.emailOn = true;
  await page.reload();
  await expect(page.getByRole("heading", { name: "Email notices" })).toBeVisible();
  const receipt = page.getByLabel("A receipt when a gift is recorded");
  const used = page.getByLabel("A note when a payout draws on my gift");
  await expect(receipt).not.toBeChecked();
  await expect(used).not.toBeChecked();

  await receipt.check();
  await expect(page.getByText("Saved.")).toBeVisible();
  expect(state.receipt).toBe(true);
  expect(state.used).toBe(false);
  await used.check();
  await expect.poll(() => state.used).toBe(true);
  await receipt.uncheck();
  await expect.poll(() => state.receipt).toBe(false);
  expect(state.used).toBe(true);
});

test("a donor adds funds with mobile money, then cashes out with a passkey", async ({ page }) => {
  await withAuthenticator(page);
  const state = await stubAccount(page);
  const orders: Record<string, Record<string, unknown>> = {};
  let topup: { usd: number; currency: string; phone: string } | null = null;
  let cashout: Record<string, unknown> | null = null;
  const base = { usd: "10.00", currency: "KES", units: "10000000", phone_last4: "0001", sandbox: true, created_at: "2026-12-18T10:00:00Z" };

  await page.route("**/api/donor/ramp/config", (r) =>
    json(r, { enabled: true, mode: "float", sandbox: true, currencies: [{ code: "KES", rate: "129.5", as_of: "2026-12-18T09:00:00Z", minor_digits: 2, stale: false }], buy_spread_bps: 100, sell_spread_bps: 100, min_usd: 1, max_usd: 100, donor_daily_usd: 300 }),
  );
  await page.route("**/api/donor/ramp/quote", (r) => {
    const b = r.request().postDataJSON() as { kind: string };
    return json(r, { kind: b.kind, usd: "10.00", currency: "KES", local_amount: b.kind === "topup" ? "1,307.95" : "1,282.05", units: "10000000", denom: "umec", rate: "129.5", spread_bps: 100, sandbox: true });
  });
  await page.route("**/api/donor/ramp/topup", (r) => {
    topup = r.request().postDataJSON();
    orders.o1 = { ...base, id: "rmp_o1", kind: "topup", status: "awaiting_payment", local_amount: "1,307.95", can_simulate: true, events: [{ kind: "created", detail: "Waiting for you to approve 1,307.95 KES on your phone.", at: "2026-12-18T10:00:00Z" }] };
    return json(r, orders.o1, 201);
  });
  await page.route("**/api/donor/ramp/orders/rmp_o1/simulate", (r) => {
    orders.o1 = { ...orders.o1, status: "completed", can_simulate: false, events: [{ kind: "completed", detail: "The MEC is in your wallet.", at: "2026-12-18T10:01:00Z" }] };
    return json(r, orders.o1);
  });
  await page.route("**/api/donor/ramp/orders/rmp_o1", (r) => json(r, orders.o1));
  await page.route("**/api/donor/ramp/cashout/begin", (r) =>
    json(r, {
      kind: "cashout", usd: "10.00", currency: "KES", local_amount: "1,282.05", units: "10000000", denom: "umec", rate: "129.5", spread_bps: 100, sandbox: true, challenge_id: "dch_cash",
      options: { publicKey: { challenge: b64u("cashout-challenge-0123456789ab"), rpId: "localhost", allowCredentials: [{ type: "public-key", id: state.credentialId }], userVerification: "required", timeout: 60000 } },
    }),
  );
  await page.route("**/api/donor/ramp/cashout/finish", (r) => {
    cashout = r.request().postDataJSON();
    return json(r, { ...base, id: "rmp_o2", kind: "cashout", status: "completed", local_amount: "1,282.05", can_simulate: false, events: [{ kind: "completed", detail: "The mobile money was sent.", at: "2026-12-18T10:02:00Z" }] }, 201);
  });

  // an account with a passkey
  await page.goto("/account");
  await page.getByRole("button", { name: "Create an account with a passkey" }).click();
  await page.getByLabel("I have saved my recovery code").check();
  await page.getByRole("button", { name: "Continue to my account" }).click();

  await expect(page.getByRole("heading", { name: "Mobile money and MEC" })).toBeVisible();
  await expect(page.getByText(/Test network: no real mobile money moves/).first()).toBeVisible();
  const start = page.getByRole("button", { name: "Pay with mobile money" });
  await expect(start).toBeDisabled(); // no number yet
  await page.getByLabel(/Mobile money number/).fill("+254700000001");
  // the price is on screen before anything is asked
  await expect(page.getByText(/You pay\s+1,307\.95 KES for \$10\.00 of MEC/)).toBeVisible();
  await expect(page.getByText(/including a 1\.00% charge/)).toBeVisible();
  await start.click();
  expect(topup).toEqual({ usd: 10, currency: "KES", phone: "+254700000001" });
  await expect(page.getByText(/Waiting for you to approve on your phone/)).toBeVisible();
  await page.getByRole("button", { name: "Approve on my phone (test)" }).click();
  await expect(page.getByText(/Top-up of \$10\.00 \(1,307\.95 KES\): Done/)).toBeVisible();
  await expect(page.getByText("The MEC is in your wallet.")).toBeVisible();

  // cash out: a different price, and the passkey approves it
  await page.getByRole("button", { name: "Make another" }).click();
  await page.getByRole("tab", { name: "Cash out" }).click();
  await expect(page.getByText(/You receive\s+1,282\.05 KES/)).toBeVisible();
  await page.getByLabel(/Mobile money number/).fill("+254700000002");
  await page.getByRole("button", { name: "Cash out to mobile money" }).click();
  await expect(page.getByText(/Cash-out of \$10\.00 \(1,282\.05 KES\): Done/)).toBeVisible();
  const sent = cashout as unknown as { challenge_id: string; credential: { response: { authenticatorData: string; signature: string; clientDataJSON: string } } };
  expect(sent.challenge_id).toBe("dch_cash");
  expect(JSON.parse(Buffer.from(sent.credential.response.clientDataJSON, "base64url").toString()).type).toBe("webauthn.get");
  expect(sent.credential.response.signature.length).toBeGreaterThan(40);
});

test("in provider mode the donor is sent to the partner with their wallet, and nothing is quoted here", async ({ page }) => {
  const state = await stubAccount(page);
  state.signedIn = true;
  await page.route("**/api/donor/ramp/config", (r) => json(r, { enabled: true, mode: "provider", sell_url: "https://ramp.example/sell" }));
  await page.route("**/api/donor/ramp/topup", (r) => json(r, { mode: "provider", checkout_url: `https://ramp.example/buy?address=${ADDRESS}`, address: ADDRESS, note: "" }));
  await page.goto("/account");
  await expect(page.getByRole("heading", { name: "Add funds with mobile money" })).toBeVisible();
  await page.getByRole("button", { name: "Get a link" }).click();
  await expect(page.getByRole("link", { name: "Continue to our ramp partner" })).toHaveAttribute("href", `https://ramp.example/buy?address=${ADDRESS}`);
  await expect(page.getByRole("link", { name: /Cash out MEC to mobile money with the partner/ })).toHaveAttribute("href", "https://ramp.example/sell");
});

test("nothing about conversion shows when it is off", async ({ page }) => {
  const state = await stubAccount(page);
  state.signedIn = true;
  await page.route("**/api/donor/ramp/config", (r) => json(r, { enabled: false }));
  await page.goto("/account");
  await expect(page.getByRole("heading", { name: "Your wallet", exact: true })).toBeVisible();
  await expect(page.getByRole("heading", { name: /Mobile money/ })).toHaveCount(0);
});
