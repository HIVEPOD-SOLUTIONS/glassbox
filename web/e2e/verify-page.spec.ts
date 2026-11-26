import { expect, test } from "@playwright/test";

test("a pasted record is checked, and one changed character is caught", async ({ page }) => {
  await page.goto("/verify");
  await page.getByRole("button", { name: "Load the latest record from the log" }).click();
  await expect(page.getByLabel("Leaf hash")).not.toHaveValue("");
  await page.getByRole("button", { name: "Check", exact: true }).click();
  const result = page.getByRole("status");
  await expect(result).toContainText("Hash matches this record");
  await expect(result).toContainText("Signature verifies against the signer's key");
  await expect(result).toContainText(/Record is in the log at size \d+/);

  const json = await page.getByLabel("Record (JSON)").inputValue();
  await page.getByLabel("Record (JSON)").fill(json.replace('"v": 1', '"v": 2'));
  await page.getByRole("button", { name: "Check", exact: true }).click();
  await expect(result).toContainText("Hash does not match");
  await expect(result).toContainText("Signature does not verify");
  await expect(result).toContainText("Record is not in the log at that index");
});
