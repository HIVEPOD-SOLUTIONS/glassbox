import type { Page } from "@playwright/test";

/** The panel every page uses to report what this browser verified. */
export const audit = (page: Page) => page.locator('[aria-label="Verification in this browser"]');

/** Serve a log whose records have been altered, as a dishonest server would. */
export async function tamperWithEntries(page: Page, index = 3) {
  await page.route(/\/v1\/entries\?from=/, async (route) => {
    const res = await route.fetch();
    const body = await res.json();
    if (body.entries?.[index]) body.entries[index].record.body = { ...body.entries[index].record.body, tampered: true };
    await route.fulfill({ response: res, json: body });
  });
}

import { expect } from "@playwright/test";

export const staffId = process.env.E2E_STAFF_ID ?? "stf_lead";
export const staffToken = process.env.E2E_STAFF_TOKEN ?? "dev-staff-token";

/** Open a staff page and sign in through the form, as a person would. */
export async function staffSignIn(page: Page, path = "/charity") {
  await page.goto(path);
  await page.getByLabel("Staff ID").fill(staffId);
  await page.getByLabel("Access token").fill(staffToken);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByLabel("Staff ID")).toHaveCount(0);
}
