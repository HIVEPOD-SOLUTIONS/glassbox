// A programme lead signs a rule with their own passkey: no seed is pasted. Chrome's virtual authenticator
// stands in for the device (an ES256 credential that verifies the user). The browser asks it to sign the
// record's hash, the API accepts the assertion as the signature, the log appends it, and the browser
// verifies it again from the log with the Rust verifier.
import { expect, test } from "@playwright/test";
import type { Browser, Page } from "@playwright/test";

import { staffToken, staffSignIn } from "./helpers";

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

/** An admin adds a programme lead (who has no Ed25519 key at all); the person adds a passkey on their own device and signs in with it. */
async function personWithPasskey(browser: Browser, name: string) {
  const admin = await device(browser);
  await admin.page.goto("/charity");
  await admin.page.getByLabel("Staff ID").fill("stf_admin");
  await admin.page.getByLabel("Access token").fill(staffToken);
  await admin.page.getByRole("button", { name: "Sign in" }).click();
  await expect(admin.page.getByText(/Signed in as/)).toBeVisible();
  await admin.page.getByLabel("Name", { exact: true }).fill(name);
  await admin.page.getByLabel("Role").selectOption("program_lead");
  await admin.page.getByRole("button", { name: "Add and create link" }).click();
  const link = admin.page.getByRole("textbox", { name: "Enrollment link" });
  await expect(link).toBeVisible();
  const url = await link.inputValue();
  await admin.context.close();

  const person = await device(browser);
  await person.page.goto(url);
  await person.page.getByLabel("Name for this passkey").fill(`${name}'s laptop`);
  await person.page.getByRole("button", { name: "Create passkey" }).click();
  await expect(person.page.getByRole("heading", { name: "Passkey added" })).toBeVisible();
  await person.page.goto("/charity/rules/new");
  await person.page.getByRole("button", { name: "Use a passkey" }).click();
  await expect(person.page.getByRole("heading", { name: /New rule version/ })).toBeVisible();
  return person;
}

async function verifiesFromTheLog(page: Page) {
  await page.getByRole("link", { name: "See the signed record on the public log" }).click();
  await page.getByRole("button", { name: "Verify in this browser" }).click();
  const result = page.getByRole("status");
  await expect(result).toContainText("Record hash matches the log");
  await expect(result).toContainText("Signature verifies against the signer's key");
  await expect(page.getByText(/webauthn-es256:/).first()).toBeVisible();
}

test("a rule is signed with the approver's own passkey and verifies from the log", async ({ browser }) => {
  const pat = await personWithPasskey(browser, "Pat Signer");
  // Draft, then sign with the passkey: there is no seed box.
  await pat.page.getByLabel("Maximum award (USD)").fill("235");
  await pat.page.getByLabel("Takes effect").fill("2099-01-25");
  await pat.page.getByRole("button", { name: "Save draft" }).click();
  await expect(pat.page.getByLabel("Signing seed (base64)")).toHaveCount(0);
  await pat.page.getByRole("button", { name: "Sign with passkey and publish" }).click();
  await expect(pat.page.getByText("Published and signed")).toBeVisible();
  // The public log holds a passkey-signed record, and the browser checks it without trusting the server.
  await verifiesFromTheLog(pat.page);
  await pat.context.close();
});

test("a second person finds a colleague's draft, reviews it, and publishes it with their passkey", async ({ browser }) => {
  // One person drafts and stops. (Development mode lets one person do both; this test is about what the second person sees.)
  const author = await browser.newContext();
  const authorPage = await author.newPage();
  await staffSignIn(authorPage, "/charity/rules/new");
  await authorPage.getByLabel("Maximum award (USD)").fill("225");
  await authorPage.getByLabel("Takes effect").fill("2099-01-26");
  await authorPage.getByRole("button", { name: "Save draft" }).click();
  await expect(authorPage.getByLabel("Signing seed (base64)")).toBeVisible();
  await author.close();

  const quinn = await personWithPasskey(browser, "Quinn Signer");
  const waiting = quinn.page.getByRole("region", { name: "Drafts waiting to be published" });
  await expect(waiting).toContainText("takes effect 2099-01-26");
  await expect(waiting).toContainText("Drafted by");
  await waiting.getByRole("button", { name: "Review and publish" }).click();
  await expect(quinn.page.getByText(/drafted by .*\./)).toBeVisible();
  await quinn.page.getByRole("button", { name: "Sign with passkey and publish" }).click();
  await expect(quinn.page.getByText("Published and signed")).toBeVisible();
  await verifiesFromTheLog(quinn.page);
  await quinn.context.close();
});
