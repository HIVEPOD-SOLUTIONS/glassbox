// The delegation token inspector runs the Rust delegation crate as WASM, on a token the Go
// implementation issued (lib/testdata/vectors.json).
import fs from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";

const vectors = JSON.parse(fs.readFileSync(path.resolve(__dirname, "../../lib/testdata/vectors.json"), "utf8"));
const token: string = vectors.biscuit.tokens[0].token_b64;
const rootDid = (() => {
  // The vector root is the dev charity key, which the API reports as the charity's root key.
  return vectors.keys.charity as string;
})();

test("a Go-issued token is read, checked against the charity key and tried against the gateway's rules", async ({ page }) => {
  await page.goto("/developers");
  const panel = page.locator("section", { has: page.locator("#inspect") });
  await panel.getByLabel("Charity root key").fill(rootDid);
  await panel.getByLabel("Token (base64)").fill(token);
  await panel.getByRole("button", { name: "Inspect" }).click();
  await expect(panel).toContainText("Signed by the charity root key");
  await expect(panel).toContainText("Tools: treasury.pay");
  await expect(panel).toContainText("$250.00 per payout");

  await panel.getByLabel("Amount in dollars").fill("300");
  await panel.getByRole("button", { name: "Authorize" }).click();
  await expect(panel).toContainText("Refused: amount_cap");

  await panel.getByLabel("Amount in dollars").fill("100");
  await panel.getByRole("button", { name: "Authorize" }).click();
  await expect(panel).toContainText("Allowed");

  await panel.getByLabel("Charity root key").fill(vectors.keys.api);
  await panel.getByRole("button", { name: "Inspect" }).click();
  await expect(panel).toContainText("Not signed by this root key");
});
