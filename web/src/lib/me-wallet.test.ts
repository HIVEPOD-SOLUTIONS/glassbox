import { readFileSync } from "node:fs";
import { createHash } from "node:crypto";
import { Secp256k1, Secp256k1Signature } from "@cosmjs/crypto";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TxRaw } from "cosmjs-types/cosmos/tx/v1beta1/tx";
import { buildDepositTx, openWallet, sendDeposit, type ChainInfo } from "./me-wallet";

// Written by lib/chain/deposit_tx_vector_test.go: the bytes the Go services put on the chain for the same deposit.
const v = JSON.parse(readFileSync(new URL("../../../lib/chain/testdata/deposit_tx_vector.json", import.meta.url), "utf8"));
const hex = (b: Uint8Array) => Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
const unhex = (h: string) => Uint8Array.from(h.match(/../g) ?? [], (b) => parseInt(b, 16));

describe("buildDepositTx", () => {
  it("builds the same bytes as the Go chain client", () => {
    const tx = buildDepositTx({
      sender: v.sender, contract: v.contract, msg: v.msg, denom: v.denom, amount: v.amount, feeAmount: v.fee_amount, gasLimit: BigInt(v.gas_limit),
      pubkey: unhex(v.pubkey_hex), sequence: BigInt(v.sequence), accountNumber: BigInt(v.account_number), chainId: v.chain_id,
    });
    expect(hex(tx.body)).toBe(v.body_hex);
    expect(hex(tx.authInfo)).toBe(v.auth_info_hex);
    expect(hex(tx.signDoc)).toBe(v.sign_doc_hex);
  });
});

// A throwaway recovery phrase that holds nothing anywhere: the standard BIP-39 test vector.
const PHRASE = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about";
const info: ChainInfo = { contract: v.contract, denom: "umec", chain_id: "mechain_400-1", rest_url: "https://node.test", bech32_prefix: "me", fee_amount: "10000", gas_limit: "400000" };

type Reply = { status?: number; body: unknown };
function chain(routes: { balance?: string; account?: Reply; broadcast?: Reply; txs?: Reply[] }) {
  const sent: { tx_bytes: string }[] = [];
  const txs = [...(routes.txs ?? [])];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const u = new URL(url);
      const reply = (r: Reply) => ({ status: r.status ?? 200, json: async () => r.body });
      if (u.pathname.includes("/bank/v1beta1/balances/")) return reply({ body: { balance: { denom: "umec", amount: routes.balance ?? "0" } } });
      if (u.pathname.includes("/auth/v1beta1/accounts/")) return reply(routes.account ?? { body: { account: { "@type": "/ethermint.types.v1.EthAccount", base_account: { account_number: "42", sequence: "3" } } } });
      if (u.pathname === "/cosmos/tx/v1beta1/txs" && init?.method === "POST") {
        sent.push(JSON.parse(String(init.body)));
        return reply(routes.broadcast ?? { body: { tx_response: { code: 0, txhash: "AB".repeat(32) } } });
      }
      if (u.pathname.startsWith("/cosmos/tx/v1beta1/txs/")) return reply(txs.shift() ?? { status: 404, body: {} });
      return reply({ status: 404, body: {} });
    }),
  );
  return sent;
}

describe("the programmatic wallet", () => {
  afterEach(() => vi.unstubAllGlobals());
  const args = { amount: "10000000", msg: v.msg };

  it("derives a me address from a recovery phrase and from a private key", async () => {
    chain({ balance: "5" });
    const w = await openWallet(PHRASE, info);
    expect(w.address).toMatch(/^me1[0-9a-z]{38}$/);
    expect(w.balance).toBe(5n);
    expect(w.pubkey).toHaveLength(33);
    const k = await openWallet("0x" + "11".repeat(32), info);
    expect(k.address).toMatch(/^me1[0-9a-z]{38}$/);
    expect(k.address).not.toBe(w.address);
    expect(k.pubkey).toHaveLength(33);
  });

  it("refuses a phrase of the wrong length or with a bad word, and says why", async () => {
    chain({});
    await expect(openWallet("one two three", info)).rejects.toThrow(/12 or 24 word/);
    await expect(openWallet("abandon ".repeat(11) + "zzzzzz", info)).rejects.toThrow(/not valid/);
  });

  it("signs a transaction the chain would accept, and returns the hash once it is included", async () => {
    const sent = chain({ balance: "50000000", txs: [{ body: { tx_response: { code: 0 } } }] });
    const w = await openWallet(PHRASE, info);
    const hash = await sendDeposit(w, info, args, 1);
    expect(hash).toBe("AB".repeat(32));
    expect(sent).toHaveLength(1);

    // What went to the node: the deposit message with funds, signed by this wallet's key over the SignDoc.
    const raw = TxRaw.decode(Uint8Array.from(atob(sent[0].tx_bytes), (c) => c.charCodeAt(0)));
    const sig = Secp256k1Signature.fromFixedLength(raw.signatures[0]);
    const digest = createHash("sha256").update(buildDepositTx({
      sender: w.address, contract: v.contract, msg: v.msg, denom: "umec", amount: args.amount, feeAmount: "10000", gasLimit: 400000n,
      pubkey: w.pubkey, sequence: 3n, accountNumber: 42n, chainId: "mechain_400-1",
    }).signDoc).digest();
    expect(await Secp256k1.verifySignature(sig, digest, w.pubkey)).toBe(true);
  });

  it("will not send when the balance cannot cover the gift and the fee", async () => {
    const sent = chain({ balance: "10000000" }); // the gift alone, no fee
    const w = await openWallet(PHRASE, info);
    await expect(sendDeposit(w, info, args, 1)).rejects.toThrow(/needs 10010000/);
    expect(sent).toHaveLength(0);
  });

  it("explains a wallet the chain has never seen", async () => {
    chain({ balance: "99999999", account: { status: 404, body: { message: "account not found" } } });
    const w = await openWallet(PHRASE, info);
    await expect(sendDeposit(w, info, args, 1)).rejects.toThrow(/no account for this wallet/);
  });

  it("reports a refused broadcast and a transaction that fails on chain", async () => {
    chain({ balance: "99999999", broadcast: { body: { tx_response: { code: 13, txhash: "CD".repeat(32), raw_log: "insufficient fee" } } } });
    await expect(sendDeposit(await openWallet(PHRASE, info), info, args, 1)).rejects.toThrow(/insufficient fee/);

    chain({ balance: "99999999", txs: [{ body: { tx_response: { code: 5, raw_log: "out of gas" } } }] });
    await expect(sendDeposit(await openWallet(PHRASE, info), info, args, 1)).rejects.toThrow(/failed: out of gas/);
  });

  it("gives the hash back when the chain is slow, so the gift can still be recorded", async () => {
    chain({ balance: "99999999" });
    vi.useFakeTimers();
    const p = sendDeposit(await openWallet(PHRASE, info), info, args, 1);
    const assertion = expect(p).rejects.toThrow(new RegExp("AB".repeat(32)));
    await vi.advanceTimersByTimeAsync(100);
    await assertion;
    vi.useRealTimers();
  });
});
