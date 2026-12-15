// A programme lead signs a rule with their own passkey: no seed is pasted. Chrome's virtual authenticator
// stands in for the device (an ES256 credential that verifies the user). The browser asks it to sign the
// record's hash, the API accepts the assertion as the signature, the log appends it, and the browser
// verifies it again from the log with the Rust verifier.
import { expect, test } from "@playwright/test";
import type { Browser } from "@playwright/test";

import { staffToken } from "./helpers";

test.skip(({ browserName }) => browserName !== "chromium", "WebAuthn virtual authenticators are a Chrome DevTools Protocol feature");

async function device(browser: Browser) {
  const context = await browser.newContext();
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: { protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });
  return { context, page };
}

test("a rule is signed with the approver's own passkey and verifies from the log", async ({ browser }) => {
  // An admin adds a programme lead, who has no Ed25519 key at all.
  const admin = await device(browser);
  await admin.page.goto("/charity");
  await admin.page.getByLabel("Staff ID").fill("stf_admin");
  await admin.page.getByLabel("Access token").fill(staffToken);
  await admin.page.getByRole("button", { name: "Sign in" }).click();
  await expect(admin.page.getByText(/Signed in as/)).toBeVisible();
  await admin.page.getByLabel("Name", { exact: true }).fill("Pat Signer");
  await admin.page.getByLabel("Role").selectOption("program_lead");
  await admin.page.getByRole("button", { name: "Add and create link" }).click();
  const link = admin.page.getByRole("textbox", { name: "Enrollment link" });
  await expect(link).toBeVisible();
  const url = await link.inputValue();
  await admin.context.close();

  // Pat adds a passkey on their own device and signs in with it.
  const pat = await device(browser);
  await pat.page.goto(url);
  await pat.page.getByLabel("Name for this passkey").fill("Pat's laptop");
  await pat.page.getByRole("button", { name: "Create passkey" }).click();
  await expect(pat.page.getByRole("heading", { name: "Passkey added" })).toBeVisible();
  await pat.page.goto("/charity/rules/new");
  await pat.page.getByRole("button", { name: "Use a passkey" }).click();
  await expect(pat.page.getByRole("heading", { name: /New rule version/ })).toBeVisible();

  // Draft, then sign with the passkey: there is no seed box.
  await pat.page.getByLabel("Maximum award (USD)").fill("235");
  await pat.page.getByLabel("Takes effect").fill("2099-01-25");
  await pat.page.getByRole("button", { name: "Save draft" }).click();
  await expect(pat.page.getByLabel("Signing seed (base64)")).toHaveCount(0);
  await pat.page.getByRole("button", { name: "Sign with passkey and publish" }).click();
  await expect(pat.page.getByText("Published and signed")).toBeVisible();

  // The public log holds a passkey-signed record, and the browser checks it without trusting the server.
  await pat.page.getByRole("link", { name: "See the signed record on the public log" }).click();
  await pat.page.getByRole("button", { name: "Verify in this browser" }).click();
  const result = pat.page.getByRole("status");
  await expect(result).toContainText("Record hash matches the log");
  await expect(result).toContainText("Signature verifies against the signer's key");
  await expect(pat.page.getByText(/webauthn-es256:/).first()).toBeVisible();
  await pat.context.close();
});
