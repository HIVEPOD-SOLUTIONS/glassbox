import { expect, test } from "@playwright/test";

// scripts/e2e.sh runs lib/attest/cmd/attestdemo against the stack. Everything attested there is
// SYNTHETIC (a test enclave and a test root, enabled by ATTEST_TEST_ROOT_PEM); nothing here talks to
// AWS or proves anything about real hardware, and the page must say so.

const section = (page: import("@playwright/test").Page, model: string) => page.locator("section", { has: page.getByRole("heading", { name: model }) });

test("a verified receipt is described plainly, and never as AWS when the chain ends at a test root", async ({ page }) => {
  await page.goto("/models");
  await expect(page.getByTestId("test-root-banner")).toContainText("TEST attestation root");
  const s = section(page, "e2e-attested-model");
  await expect(s.getByTestId("attest-summary")).toContainText("1 hardware-attested and verified");
  const r = s.getByTestId("attest-receipt");
  await expect(r).toHaveAttribute("data-state", "verified");
  await expect(r).toContainText("Verified against a TEST root, not AWS");
  await expect(r).not.toContainText("Verified by AWS Nitro");
  await expect(r).toContainText("matches the published manifest");
  await expect(r).toContainText("Enclave image measurement (PCR0)");
});

test("a receipt from the wrong enclave image is shown as failed, with the reason", async ({ page }) => {
  await page.goto("/models");
  const s = section(page, "e2e-wrong-image-model");
  await expect(s.getByTestId("attest-summary")).toContainText("1 failed verification");
  await expect(s.getByTestId("attest-receipt")).toContainText("the enclave image's measurement is not the one the model manifest allows");
});

test("an unattested receipt is called unattested", async ({ page }) => {
  await page.goto("/models");
  const s = section(page, "e2e-unattested-model");
  await expect(s.getByTestId("attest-summary")).toContainText("1 not attested");
  await expect(s.getByTestId("attest-receipt")).toContainText("nothing proves which hardware ran them");
});

test("a document altered on the way is caught by its hash", async ({ page }) => {
  await page.route(/\/v1\/attestations\/sha256:/, async (route) => {
    const res = await route.fetch();
    const bytes = Buffer.from(await res.body());
    bytes[bytes.length - 1] ^= 1;
    await route.fulfill({ response: res, body: bytes });
  });
  await page.goto("/models");
  const s = section(page, "e2e-attested-model");
  await expect(s.getByTestId("attest-receipt")).toHaveAttribute("data-state", "failed");
  await expect(s.getByTestId("attest-receipt")).toContainText("hash differs");
});

test("when the document cannot be fetched the page says it could not check", async ({ page }) => {
  await page.route(/\/v1\/attestations\/sha256:/, (route) => route.abort());
  await page.goto("/models");
  const s = section(page, "e2e-attested-model");
  await expect(s.getByTestId("attest-receipt")).toHaveAttribute("data-state", "unchecked");
  await expect(s.getByTestId("attest-receipt")).toContainText("nothing is claimed");
});
