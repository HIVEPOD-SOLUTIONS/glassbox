// A donor with no wallet to sign with is given a one-time deposit address, pays it from anywhere, and the page follows the gift
// until it is recorded. The service's answers are stood in for here (the Go tests in services/api run the real watcher against a fake
// chain); this checks the page: the address and exact amount, the waiting states, resuming after a reload, and the tracking link.
import { expect, test } from "@playwright/test";

const cors = { "access-control-allow-origin": "*", "access-control-allow-headers": "content-type" };
const ID = "gw_e2e_test_wallet_id";
const ADDRESS = "me1xj0qphv0dpk90yq8sd9azqrq6c8484582ysjvv";
const base = { id: ID, address: ADDRESS, denom: "umec", send_units: "5010000", amount_usd: "5.00", program: "emergency-rent", expires_at: "2026-12-30T00:00:00Z" };

test("a donor pays a one-time address and the page follows the gift to its tracking link", async ({ page }) => {
  let polls = 0;
  let created: { program: string; amount: number } | null = null;

  await page.route("**/v1/donations/chain", (route) =>
    route.request().method() === "OPTIONS"
      ? route.fulfill({ status: 204, headers: { ...cors, "access-control-allow-methods": "GET, POST" } })
      : route.fulfill({
          headers: cors, contentType: "application/json",
          body: JSON.stringify({
            enabled: true, contract: "me1f0twcr8dszsc37397wnggqvfsj0xx5ts6s7cjnnjkdcvjq3a723swhesmq", denom: "umec", units_per_cent: "10000",
            chain_id: "mechain_400-1", rest_url: "https://node.test", bech32_prefix: "me", fee_amount: "10000", gas_limit: "400000", gift_wallets: true,
          }),
        }),
  );
  await page.route("**/v1/donations/wallet", async (route) => {
    const req = route.request();
    if (req.method() === "OPTIONS") return route.fulfill({ status: 204, headers: { ...cors, "access-control-allow-methods": "GET, POST" } });
    created = req.postDataJSON();
    return route.fulfill({ status: 201, headers: cors, contentType: "application/json", body: JSON.stringify({ ...base, gift_units: "5000000", fee_units: "10000", status: "awaiting_funds" }) });
  });
  await page.route(`**/v1/donations/wallet/${ID}`, (route) => {
    polls++;
    // The donor pays between the first and second look, then the deposit goes through.
    const body =
      polls === 1 ? { ...base, status: "awaiting_funds", balance_units: "0" }
      : polls === 2 ? { ...base, status: "depositing", balance_units: "5010000" }
      : { ...base, status: "recorded", balance_units: "10000", tx_hash: "AB".repeat(32), tracking_token: "trk_e2e_gift" };
    return route.fulfill({ headers: cors, contentType: "application/json", body: JSON.stringify(body) });
  });

  await page.goto("/donate");
  await page.getByLabel("Amount (USD)").fill("5");
  await expect(page.getByText("Pay from any wallet or exchange")).toBeVisible();
  await page.getByRole("button", { name: /Get a deposit address for \$5\.00/ }).click();

  // The address and the exact amount to send, with the fee in it.
  await expect(page.getByLabel("One-time deposit address", { exact: true })).toHaveValue(ADDRESS);
  await expect(page.getByText(/Send exactly\s+5010000 umec/)).toBeVisible();
  expect(created).toEqual({ program: "emergency-rent", amount: 5 });
  await expect(page.getByText(/Waiting for your payment/)).toBeVisible();

  // A reload does not lose the gift in progress.
  await page.reload();
  await expect(page.getByLabel("One-time deposit address", { exact: true })).toHaveValue(ADDRESS);

  // It follows the gift to the end without the donor doing anything.
  await expect(page.getByText(/Payment received\. Sending it into the treasury/)).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText(/Recorded: \$5\.00 for emergency-rent/)).toBeVisible({ timeout: 20_000 });
  await expect(page.getByRole("link", { name: "Open my tracking page" })).toHaveAttribute("href", "/track/trk_e2e_gift");
});

test("when one-time addresses are off, the option is not shown", async ({ page }) => {
  await page.route("**/v1/donations/chain", (route) =>
    route.fulfill({
      headers: cors, contentType: "application/json",
      body: JSON.stringify({ enabled: true, contract: "me1f0tw", denom: "umec", units_per_cent: "10000", chain_id: "mechain_400-1", rest_url: "https://node.test", bech32_prefix: "me", fee_amount: "10000", gas_limit: "400000" }),
    }),
  );
  await page.goto("/donate");
  await expect(page.getByRole("heading", { name: "Give in MEC" })).toBeVisible();
  await expect(page.getByText("Pay from any wallet or exchange")).toHaveCount(0);
});
