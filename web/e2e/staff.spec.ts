// The staff dashboard's case data holds personal details that stay off the log, but every
// decision is a signed record. The browser checks the API's answers against those records.
import { expect, test } from "@playwright/test";

const staffId = process.env.E2E_STAFF_ID ?? "stf_lead";
const staffToken = process.env.E2E_STAFF_TOKEN ?? "dev-staff-token";

async function signIn(page: import("@playwright/test").Page) {
  await page.goto("/charity");
  await page.getByLabel("Staff ID").fill(staffId);
  await page.getByLabel("Access token").fill(staffToken);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("heading", { name: "Checked against the signed log" })).toBeVisible();
}

const staffAudit = (page: import("@playwright/test").Page) => page.locator("section", { has: page.locator("#audit") });

test("the case list, review queue, appeals and treasury agree with the signed log", async ({ page }) => {
  await signIn(page);
  const panel = staffAudit(page);
  await expect(panel).toContainText(/\d+ case, review and appeal records agree with the signed decisions on the log/);
  await expect(panel).toContainText("Treasury totals match the logged donations and payouts");
});

test("a case whose outcome was changed in the database is flagged", async ({ page }) => {
  await signIn(page);
  await page.route(/\/api\/staff\/v1\/cases$/, async (route) => {
    const res = await route.fetch();
    const rows = await res.json();
    const decided = rows.find((r: { outcome: string }) => r.outcome === "approved");
    if (decided) {
      decided.outcome = "denied";
      decided.reason_code = "income";
    }
    await route.fulfill({ response: res, json: rows });
  });
  await page.reload();
  await expect(staffAudit(page)).toContainText(/disagreement.* with the signed log/);
  await expect(staffAudit(page)).toContainText(/outcome is denied here but approved on the log/);
});

test("an approval with no signed decision behind it is flagged", async ({ page }) => {
  await signIn(page);
  await page.route(/\/api\/staff\/v1\/cases$/, async (route) => {
    const res = await route.fetch();
    const rows = await res.json();
    rows.unshift({ case_id: "case_FORGED00000000000000", program: "emergency-rent", channel: "sms", status: "decided", created_at: new Date().toISOString(), identity_status: "verified", outcome: "approved", amount: 250, reason_code: "eligible" });
    await route.fulfill({ response: res, json: rows });
  });
  await page.reload();
  await expect(staffAudit(page)).toContainText(/no signed decision for this case is on the log/);
});
