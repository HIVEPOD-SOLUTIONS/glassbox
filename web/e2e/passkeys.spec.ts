// Passkey sign-in against the real stack (scripts/e2e.sh runs it with STAFF_AUTH=both and the
// WebAuthn origin http://localhost:3100). Chrome's virtual authenticator stands in for a device
// that confirms the user. That authenticator is a Chrome DevTools Protocol feature, so this
// spec runs in chromium only. Refusing the shared token under STAFF_AUTH=passkey cannot be
// checked here, because the mode is fixed for the whole run; it is covered by the Go mode matrix
// (TestStaffAuthModeMatrix in services/api).
import { expect, test } from "@playwright/test";
import type { Browser, BrowserContext, Page } from "@playwright/test";

import { staffToken } from "./helpers";

test.skip(({ browserName }) => browserName !== "chromium", "WebAuthn virtual authenticators are a Chrome DevTools Protocol feature; Firefox and WebKit have no equivalent");
test.describe.configure({ mode: "serial" });

/** A fresh browser context with its own virtual authenticator (an internal, PIN or biometric device that always verifies). */
async function device(browser: Browser): Promise<{ context: BrowserContext; page: Page }> {
  const context = await browser.newContext();
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: { protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });
  return { context, page };
}

async function tokenSignIn(page: Page, id: string) {
  await page.goto("/charity");
  await page.getByLabel("Staff ID").fill(id);
  await page.getByLabel("Access token").fill(staffToken);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByText(/Signed in as/)).toBeVisible();
}

async function enrollmentLinkFor(page: Page, name: string): Promise<string> {
  await page.getByRole("button", { name: `Create enrollment link for ${name}` }).click();
  const link = page.getByRole("textbox", { name: "Enrollment link" });
  await expect(link).toBeVisible();
  return link.inputValue();
}

let link = "";
const REVIEWER = "Case Reviewer";

test("an admin signs in with the shared token and makes an enrollment link for a staff member", async ({ browser }) => {
  const { context, page } = await device(browser);
  await tokenSignIn(page, "stf_admin");
  await expect(page.getByRole("heading", { name: "Passkeys", exact: true })).toBeVisible();
  link = await enrollmentLinkFor(page, REVIEWER);
  expect(link).toMatch(/^http:\/\/localhost:3100\/charity\/enroll\?token=pke_[\w-]{32}$/);
  await context.close();
});

test("the staff member opens the link in a fresh browser and adds a passkey; the link works once", async ({ browser }) => {
  const staff = await device(browser);
  await staff.page.goto(link);
  await expect(staff.page.getByRole("heading", { name: "Add a passkey" })).toBeVisible();
  // The secret leaves the address bar as soon as the page has read it.
  await expect(async () => expect(staff.page.url()).not.toContain("token=")).toPass();
  await staff.page.getByLabel("Name for this passkey").fill("E2E laptop");
  await staff.page.getByRole("button", { name: "Create passkey" }).click();
  await expect(staff.page.getByRole("heading", { name: "Passkey added" })).toBeVisible();
  await expect(staff.page.getByText(`${REVIEWER} can now sign in`)).toBeVisible();

  // The same link, on another device, is refused in plain words.
  const other = await device(browser);
  await other.page.goto(link);
  await other.page.getByRole("button", { name: "Create passkey" }).click();
  await expect(other.page.locator("p[role=alert]")).toContainText(/expired or was already used/i);
  await other.context.close();
  await staff.context.close();
});

test("the staff member signs in with the passkey alone, signs out and in again, and can remove the passkey", async ({ browser }) => {
  // A new context has no authenticator, so keep working in one that has the credential.
  const staff = await device(browser);
  const { page, context } = staff;
  // Register again here: this context stands for the member's own device.
  const admin = await device(browser);
  await tokenSignIn(admin.page, "stf_admin");
  const freshLink = await enrollmentLinkFor(admin.page, REVIEWER);
  await admin.context.close();
  await page.goto(freshLink);
  await page.getByLabel("Name for this passkey").fill("Work laptop");
  await page.getByRole("button", { name: "Create passkey" }).click();
  await expect(page.getByRole("heading", { name: "Passkey added" })).toBeVisible();

  await page.goto("/charity");
  await expect(page.getByLabel("Staff ID")).toBeVisible(); // both modes: the token form is still offered
  await page.getByRole("button", { name: "Use a passkey" }).click(); // nothing typed
  await expect(page.getByText(`Signed in as ${REVIEWER}`)).toBeVisible();
  await expect(page.getByRole("heading", { name: "Checked against the signed log" })).toBeVisible();

  // The session cookie is httpOnly and SameSite=Strict, and page scripts cannot read it.
  const cookie = (await context.cookies()).find((c) => c.name === "gb_staff_session");
  expect(cookie?.httpOnly).toBe(true);
  expect(cookie?.sameSite).toBe("Strict");
  expect(await page.evaluate(() => document.cookie)).not.toContain("gb_staff_session");
  expect((await context.cookies()).some((c) => c.name === "gb_staff_token")).toBe(false);

  // Roles still apply: a reviewer sees no staff list.
  await expect(page.getByRole("button", { name: /Create enrollment link for/ })).toHaveCount(0);

  await page.getByRole("button", { name: "Sign out" }).click();
  // Signing out leaves the staff area: the member lands on the public landing page, with the session gone.
  await expect(page).toHaveURL(/\/$/);
  await expect(page.getByRole("heading", { name: "Aid you can check." })).toBeVisible();
  expect((await context.cookies()).some((c) => c.name === "gb_staff_session")).toBe(false);
  // The staff area asks for a sign-in again, and the passkey still works.
  await page.goto("/charity");
  await expect(page.getByRole("heading", { name: "Charity staff sign in" })).toBeVisible();
  await page.getByRole("button", { name: "Use a passkey" }).click();
  await expect(page.getByText(`Signed in as ${REVIEWER}`)).toBeVisible();

  // Revoking the passkey ends the session and the passkey no longer works.
  const panel = page.locator("section", { has: page.locator("#passkeys") });
  await expect(panel.getByRole("list", { name: "Your passkeys" })).toContainText("Work laptop");
  // The question is asked in place (a browser dialog is blocked in some browsers and silently does nothing).
  await panel.getByRole("listitem").filter({ hasText: "Work laptop" }).getByRole("button", { name: "Remove", exact: true }).click();
  await expect(panel.getByRole("group", { name: /Remove the passkey "Work laptop"/ })).toBeVisible();
  await panel.getByRole("button", { name: "Yes, remove" }).click();
  // The revoke call has finished once the panel's own reload is refused (this session just ended).
  await expect(panel.getByText(/You have no passkey yet/)).toBeVisible();
  await page.reload();
  await expect(page.getByRole("heading", { name: "Charity staff sign in" })).toBeVisible();
  await page.getByRole("button", { name: "Use a passkey" }).click();
  await expect(page.locator("p[role=alert]")).toContainText("That passkey was not accepted");
  await context.close();
});

test("the shared token still works beside passkeys in both mode, for the existing staff flow", async ({ browser }) => {
  const { context, page } = await device(browser);
  await tokenSignIn(page, "stf_lead");
  await expect(page.getByRole("heading", { name: "Passkeys", exact: true })).toBeVisible();
  // A programme lead is not an admin: no staff list, just their own (empty) passkeys.
  await expect(page.getByRole("button", { name: /Create enrollment link for/ })).toHaveCount(0);
  await context.close();
});
