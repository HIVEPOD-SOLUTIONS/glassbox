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
