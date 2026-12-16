// A donor funds the treasury from a wallet key pasted into the page. The chain is a stand-in: the node's REST answers and the
// API's chain-donation endpoints are intercepted, so this exercises the real page and its lazily loaded signing code (bundle,
// key derivation, transaction building and signing) in a browser, without a funded account. The bytes that go to the chain are
// held to the Go client's by web/src/lib/me-wallet.test.ts.
import { expect, test } from "@playwright/test";

const PHRASE = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about";
const NODE = "https://node.test";
const HASH = "AB".repeat(32);
const cors = { "access-control-allow-origin": "*", "access-control-allow-headers": "content-type" };

test("a donor pays a treasury deposit from a pasted wallet key, and the gift is recorded", async ({ page }) => {
  const broadcasts: { tx_bytes: string; mode: string }[] = [];
  let recordedHash = "";

  await page.route("**/v1/donations/chain", async (route) => {
    const req = route.request();
    if (req.method() === "POST") {
      recordedHash = (req.postDataJSON() as { tx_hash: string }).tx_hash;
      return route.fulfill({
        status: 201, headers: cors, contentType: "application/json",
        body: JSON.stringify({ donation_id: "don_x", amount_usd: "10.00", program: "emergency-rent", tx_hash: recordedHash, tracking_token: "trk_e2e" }),
      });
    }
    if (req.method() === "OPTIONS") return route.fulfill({ status: 204, headers: { ...cors, "access-control-allow-methods": "GET, POST" } });
    return route.fulfill({
      headers: cors, contentType: "application/json",
      body: JSON.stringify({
        enabled: true, contract: "me1f0twcr8dszsc37397wnggqvfsj0xx5ts6s7cjnnjkdcvjq3a723swhesmq", denom: "umec", units_per_cent: "10000",
        chain_id: "mechain_400-1", rest_url: NODE, bech32_prefix: "me", fee_amount: "10000", gas_limit: "400000",
      }),
    });
  });
  await page.route(`${NODE}/**`, async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const json = (body: unknown, status = 200) => route.fulfill({ status, headers: cors, contentType: "application/json", body: JSON.stringify(body) });
    if (req.method() === "OPTIONS") return route.fulfill({ status: 204, headers: { ...cors, "access-control-allow-methods": "GET, POST" } });
    if (url.pathname.includes("/bank/v1beta1/balances/")) return json({ balance: { denom: "umec", amount: "50000000" } });
    if (url.pathname.includes("/auth/v1beta1/accounts/")) return json({ account: { "@type": "/ethermint.types.v1.EthAccount", base_account: { account_number: "42", sequence: "3" } } });
    if (url.pathname === "/cosmos/tx/v1beta1/txs" && req.method() === "POST") {
      broadcasts.push(req.postDataJSON());
      return json({ tx_response: { code: 0, txhash: HASH } });
    }
    if (url.pathname === `/cosmos/tx/v1beta1/txs/${HASH}`) return json({ tx_response: { code: 0, txhash: HASH } });
    return json({}, 404);
  });

  await page.goto("/donate");
  await page.getByLabel("Amount (USD)").fill("10");
  await expect(page.getByRole("heading", { name: "Give in MEC" })).toBeVisible();
  await expect(page.getByText("Pay here with a wallet key")).toBeVisible();

  // A phrase that is not one is refused in plain words, and nothing is sent.
  await page.getByLabel("Recovery phrase or private key").fill("one two three");
  await page.getByRole("button", { name: "Check wallet" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "12 or 24 word" })).toBeVisible();

  await page.getByLabel("Recovery phrase or private key").fill(PHRASE);
  await page.getByRole("button", { name: "Check wallet" }).click();
  await expect(page.getByText(/holds\s+50000000 umec/)).toBeVisible();
  await expect(page.getByText(/me1[0-9a-z]{38}/).first()).toBeVisible();

  await page.getByRole("button", { name: /^Send \$10\.00 from this wallet/ }).click();
  await expect(page.getByText(/Recorded from the chain/)).toBeVisible();
  await expect(page.getByRole("link", { name: "Open my tracking page" })).toBeVisible();

  expect(broadcasts).toHaveLength(1);
  expect(broadcasts[0].mode).toBe("BROADCAST_MODE_SYNC");
  expect(broadcasts[0].tx_bytes.length).toBeGreaterThan(200);
  expect(recordedHash).toBe(HASH);
  // The key is not in the page afterwards: the form is gone with the gift recorded.
  await expect(page.getByLabel("Recovery phrase or private key")).toHaveCount(0);
});
