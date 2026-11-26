import { expect, test } from "@playwright/test";

const track = process.env.E2E_TRACK_PATH;

test("a donor's chain verifies end to end: records, approval, growth, anchor and chain", async ({ page }) => {
  test.skip(!track, "E2E_TRACK_PATH is set by scripts/e2e-run.sh from the demo run");
  await page.goto(track!);
  await page.getByRole("button", { name: "Verify in this browser" }).click();
  const result = page.getByRole("status");
  await expect(result).toContainText(/\d+ of \d+ records fully verified/);
  await expect(result).toContainText(/payout approval.* signed by the rules service for the right case/);
  await expect(result).toContainText(/commits to the first \d+ records of this log/);
  await expect(result).toContainText(/chain holds the same root for MOCK-/);
});

test("a log that serves an altered record fails the donor's check", async ({ page }) => {
  test.skip(!track, "E2E_TRACK_PATH is set by scripts/e2e-run.sh from the demo run");
  await page.route(/\/v1\/entries\?from=/, async (route) => {
    const res = await route.fetch();
    const body = await res.json();
    if (body.entries?.[4]) body.entries[4].record.body = { ...body.entries[4].record.body, tampered: true };
    await route.fulfill({ response: res, json: body });
  });
  await page.goto(track!);
  await page.getByRole("button", { name: "Verify in this browser" }).click();
  await expect(page.getByRole("status")).toContainText("do not rely on what is shown");
  await expect(page.getByRole("status")).toContainText("At least one record failed a check");
});
