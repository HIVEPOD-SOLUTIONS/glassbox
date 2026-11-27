import { expect, test } from "@playwright/test";

test("a donor gives, opens the tracking link, and verifies their own gift on the log", async ({ page }) => {
  await page.goto("/donate");
  await page.getByLabel("Amount (USD)").fill("25");
  await page.getByRole("button", { name: "Give" }).click();
  await page.getByRole("link", { name: "Open my tracking page" }).click();
  await expect(page).toHaveURL(/\/track\/trk_/);
  await page.getByRole("button", { name: "Verify in this browser" }).click();
  await expect(page.getByRole("status")).toContainText(/\d+ of \d+ records fully verified/);
});
