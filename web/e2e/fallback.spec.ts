// Browsers differ. These tests take away what a page leans on: WebCrypto's Ed25519 (older
// Firefox and Safari) and the WASM verifier itself, and check the pages degrade honestly instead
// of claiming a check they did not make.
import { expect, test } from "@playwright/test";
import { audit } from "./helpers";

const noEd25519 = () => {
  const real = SubtleCrypto.prototype.importKey;
  SubtleCrypto.prototype.importKey = function (this: SubtleCrypto, format: string, data: unknown, algo: unknown, ...rest: unknown[]) {
    if ((typeof algo === "string" ? algo : (algo as { name: string }).name) === "Ed25519") return Promise.reject(new DOMException("unsupported", "NotSupportedError"));
    return (real as (...a: unknown[]) => Promise<CryptoKey>).call(this, format, data, algo, ...rest);
  } as typeof real;
};

async function loadLatestAndCheck(page: import("@playwright/test").Page) {
  await page.goto("/verify");
  await page.getByRole("button", { name: "Load the latest record from the log" }).click();
  await expect(page.getByLabel("Leaf hash")).not.toHaveValue("");
  await page.getByRole("button", { name: "Check", exact: true }).click();
  return page.getByRole("status");
}

test("without WebCrypto Ed25519 the WASM verifier still checks signatures", async ({ page }) => {
  await page.addInitScript(noEd25519);
  const result = await loadLatestAndCheck(page);
  await expect(result).toContainText("Signature verifies against the signer's key");
  await page.goto("/fairness");
  await expect(audit(page)).toContainText(/All \d+ records verified/);
});

test("if the WASM cannot load, a record is still checked with WebCrypto and the whole-log audit says it cannot run", async ({ page }) => {
  await page.route(/verifier_bg.*\.wasm/, (route) => route.abort());
  const result = await loadLatestAndCheck(page);
  await expect(result).toContainText("Hash matches this record");
  await expect(result).toContainText("Signature verifies against the signer's key");
  await page.goto("/fairness");
  await expect(audit(page)).toContainText("The verifier could not be loaded in this browser.");
  await expect(audit(page)).not.toContainText("records verified");
});

test("with neither, the page says plainly that it cannot check signatures", async ({ page }) => {
  await page.addInitScript(noEd25519);
  await page.route(/verifier_bg.*\.wasm/, (route) => route.abort());
  const result = await loadLatestAndCheck(page);
  await expect(result).toContainText("Hash matches this record");
  await expect(result).toContainText("This browser cannot check Ed25519 signatures yet");
});
