// Every page that shows log data verifies it in the browser; a dishonest server is refused.
import { expect, test } from "@playwright/test";
import { audit, tamperWithEntries } from "./helpers";

test("fairness verifies the whole log and recomputes its own figures", async ({ page }) => {
  await page.goto("/fairness");
  await expect(audit(page)).toContainText(/All \d+ records verified/);
  await expect(audit(page)).toContainText("Every figure on this page matches what this browser recomputed");
});

test("models recompute their figures too", async ({ page }) => {
  await page.goto("/models");
  await expect(audit(page)).toContainText("Every figure on this page matches what this browser recomputed");
});

test("the home page checks the treasury totals and the records it shows", async ({ page }) => {
  await page.goto("/");
  await expect(audit(page)).toContainText(/\d+ records shown here match the verified log/);
  await expect(audit(page)).toContainText("Every figure on this page matches what this browser recomputed");
});

test("the ledger checks every record it lists and the anchors against the log and the chain", async ({ page }) => {
  await page.goto("/explorer");
  await expect(audit(page)).toContainText(/\d+ records shown here match the verified log/);
  await expect(audit(page)).toContainText(/commits to the first \d+ records of this log/);
  await expect(audit(page)).toContainText(/chain holds the same root for MOCK-/);
});

test("the network page confirms its anchors the same way", async ({ page }) => {
  await page.goto("/network");
  await expect(audit(page)).toContainText(/commits to the first \d+ records of this log/);
  await expect(audit(page)).toContainText(/chain holds the same root for MOCK-/);
});

test("a rule is proved to be the one the log published", async ({ page }) => {
  await page.goto("/rules");
  await expect(page.getByText("The rule shown hashes to the source hash")).toBeVisible();
  await expect(page.getByText(/verified log holds this rule's publication at record #\d+/)).toBeVisible();
});

test("a return visit proves the log only grew", async ({ page }) => {
  await page.goto("/network");
  await expect(audit(page)).toContainText(/First visit|only grew/);
  await page.goto("/fairness");
  await expect(audit(page)).toContainText(/The log only grew since you last checked/);
  await page.reload();
  await expect(audit(page)).toContainText(/The log only grew since you last checked/);
});

test("a server that alters one record is refused", async ({ page }) => {
  await tamperWithEntries(page);
  await page.goto("/fairness");
  await expect(audit(page)).toContainText("do not rely on what is shown");
  await expect(audit(page)).not.toContainText("Every figure on this page matches");
});

test("a server that forges the signed head is refused", async ({ page }) => {
  await page.route(/\/checkpoint$/, async (route) => {
    const res = await route.fetch();
    const head = await res.json();
    head.root = head.root.replace(/.$/, head.root.endsWith("0") ? "1" : "0");
    await route.fulfill({ response: res, json: head });
  });
  await page.goto("/network");
  await expect(audit(page)).toContainText("do not rely on what is shown");
});
