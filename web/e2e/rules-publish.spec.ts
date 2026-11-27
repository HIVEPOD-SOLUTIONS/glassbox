// A programme lead drafts and signs a rule in the browser. The signature is made with the Rust
// canonicalizer (WASM), accepted by the API, and then verified again by the browser from the log.
import crypto from "node:crypto";
import { expect, test } from "@playwright/test";
import { staffSignIn } from "./helpers";

// The dev programme lead's signing seed: sha256("glassbox-dev-key/proglead"), base64 (GLASSBOX_DEV_KEYS=1).
const seed = crypto.createHash("sha256").update("glassbox-dev-key/proglead").digest("base64");

// Each browser publishes on its own date, far in the future, so a later run is never dated before an
// earlier one and publishing changes no decision made now.
const effective = (browser: string, day = 1) => `2099-0${{ chromium: 1, firefox: 2, webkit: 3 }[browser] ?? 4}-${String(day).padStart(2, "0")}`;

test("a rule signed in the browser is accepted, logged, and verifies from the log", async ({ page, browserName }) => {
  await staffSignIn(page, "/charity/rules/new");
  await expect(page.getByRole("heading", { name: /New rule version/ })).toBeVisible();
  await page.getByLabel("Maximum award (USD)").fill("240");
  await page.getByLabel("Takes effect").fill(effective(browserName));
  await page.getByRole("button", { name: "Save draft" }).click();
  await page.getByLabel("Signing seed (base64)").fill(seed);
  await page.getByRole("button", { name: "Sign and publish" }).click();
  await expect(page.getByText("Published and signed")).toBeVisible();

  await page.getByRole("link", { name: "See the signed record on the public log" }).click();
  await page.getByRole("button", { name: "Verify in this browser" }).click();
  const result = page.getByRole("status");
  await expect(result).toContainText("Record hash matches the log");
  await expect(result).toContainText("Signature verifies against the signer's key");
});

test("a wrong signing seed is refused and nothing is published", async ({ page, browserName }) => {
  await staffSignIn(page, "/charity/rules/new");
  await page.getByLabel("Takes effect").fill(effective(browserName, 15));
  await page.getByRole("button", { name: "Save draft" }).click();
  await page.getByLabel("Signing seed (base64)").fill(crypto.createHash("sha256").update("not the lead").digest("base64"));
  await page.getByRole("button", { name: "Sign and publish" }).click();
  await expect(page.getByRole("alert").or(page.getByText(/signature|signed|not accepted|invalid/i)).first()).toBeVisible();
  await expect(page.getByText("Published and signed")).toHaveCount(0);
});

// Regression: publishing a version for a future date used to retire the current one at once, so
// nothing was in effect until that date: donations were refused and the programme list advertised a
// rule that decided nothing.
test("a rule scheduled for the future leaves giving and the offered rule untouched", async ({ page, browserName }) => {
  await staffSignIn(page, "/charity/rules/new");
  await page.getByLabel("Takes effect").fill(effective(browserName, 20));
  await page.getByRole("button", { name: "Save draft" }).click();
  await page.getByLabel("Signing seed (base64)").fill(seed);
  await page.getByRole("button", { name: "Sign and publish" }).click();
  await expect(page.getByText("Published and signed")).toBeVisible();

  // The donor is shown the version in force now, and giving still works.
  await page.goto("/donate");
  const rule = page.getByText(/^Rule: emergency-rent@\d+$/);
  await expect(rule).toBeVisible();
  await page.getByLabel("Amount (USD)").fill("10");
  await page.getByRole("button", { name: "Give" }).click();
  await expect(page.getByRole("link", { name: "Open my tracking page" })).toBeVisible();

  // The rules page marks the scheduled version as scheduled and one other as current.
  await page.goto("/rules");
  await expect(page.getByRole("button", { name: /\(scheduled\)/ }).first()).toBeVisible();
  await expect(page.getByRole("button", { name: /\(current\)/ })).toHaveCount(1);
});
