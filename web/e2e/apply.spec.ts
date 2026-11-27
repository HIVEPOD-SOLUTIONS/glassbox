// The applicant's own flow, as a person uses it. After a decision the browser checks that what it
// shows is what the rules service signed onto the log, including that the details the person
// confirmed are the ones the decision was made on.
import { expect, test, type Page } from "@playwright/test";

async function applyWith(page: Page, facts: { income: string; months: string; arrears: string; household: string }, wallet = "") {
  await page.goto("/apply");
  await page.getByLabel("Your situation").fill("I am behind on rent after losing shifts.");
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByLabel("Monthly household income (USD)").fill(facts.income);
  await page.getByLabel("Months behind on rent").fill(facts.months);
  await page.getByLabel("Rent owed (USD)").fill(facts.arrears);
  await page.getByLabel("People in your household").fill(facts.household);
  if (wallet) await page.getByLabel("Wallet address (optional)").fill(wallet);
  await page.getByRole("button", { name: "Confirm details" }).click();
}

const eligible = { income: "150", months: "2", arrears: "120", household: "3" };
const checked = (page: Page) => page.getByLabel("Checking your decision in this browser");

test("an eligible applicant's decision, facts and rule version are all confirmed against the log", async ({ page }) => {
  await applyWith(page, eligible);
  await expect(page.getByText("Eligible", { exact: true })).toBeVisible();
  await expect(checked(page)).toContainText(/Your decision is signed record #\d+ in the verified log/);
  await expect(checked(page)).toContainText("The outcome, amount and reason shown here match the signed record");
  await expect(checked(page)).toContainText("The details you confirmed are exactly the ones the rules service decided on");
  await expect(checked(page)).toContainText(/The rule version shown \(.+@\d+\) is the one that decided/);
  await expect(page.getByText("The rule shown hashes to the source hash")).toBeVisible();
});

test("a refusal can be appealed, and the appeal shows up verified on the appeals page", async ({ page }) => {
  await applyWith(page, { income: "5000", months: "0", arrears: "0", household: "1" });
  await expect(page.getByText("Not eligible under this rule")).toBeVisible();
  await expect(checked(page)).toContainText("The outcome, amount and reason shown here match the signed record");
  await page.getByRole("button", { name: "Ask a person to review this" }).click();
  await expect(page.getByText("Appeal opened.")).toBeVisible();

  await page.goto("/appeal");
  await expect(page.locator('[aria-label="Verification in this browser"]')).toContainText(/\d+ records shown here match the verified log/);
});

test("a server that decides on different details than the applicant confirmed is caught", async ({ page }) => {
  await page.route(/\/v1\/applications\/[^/]+\/confirm$/, async (route) => {
    const req = route.request();
    if (req.method() !== "POST") return route.continue();
    const body = req.postDataJSON();
    await route.continue({ postData: JSON.stringify({ ...body, facts: { ...body.facts, monthly_income_usd: body.facts.monthly_income_usd + 1 } }) });
  });
  await applyWith(page, eligible);
  await expect(checked(page)).toContainText("The details you confirmed do not match what the signed decision was made on");
});

test("a response that shows a different amount than the signed decision is caught", async ({ page }) => {
  await page.route(/\/v1\/evaluate\//, async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    const res = await route.fetch();
    const body = await res.json();
    await route.fulfill({ response: res, json: { ...body, amount: body.amount + 100 } });
  });
  await applyWith(page, eligible);
  await expect(checked(page)).toContainText(/What is shown here differs from the signed record: amount is/);
});

test("a chain-paying deployment asks for a wallet address, rejects a malformed one, and accepts a good one", async ({ page }) => {
  await applyWith(page, eligible, "not a wallet!");
  await expect(page.getByText(/does not look like a wallet address/)).toBeVisible();
  await expect(page.getByText("Eligible", { exact: true })).toHaveCount(0);

  await page.getByLabel("Wallet address (optional)").fill("me1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq");
  await page.getByRole("button", { name: "Confirm details" }).click();
  await expect(page.getByText("Eligible", { exact: true })).toBeVisible();
  // The address changes what the approval commits to; the decision must still verify end to end.
  await expect(checked(page)).toContainText("The details you confirmed are exactly the ones the rules service decided on");
});

test("the wallet field is optional", async ({ page }) => {
  await applyWith(page, eligible);
  await expect(page.getByText("Eligible", { exact: true })).toBeVisible();
});
