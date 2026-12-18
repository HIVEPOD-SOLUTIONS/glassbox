/**
 * A programmatic wallet for treasury deposits: the donor pastes a recovery phrase or a private key, and this page signs
 * the Deposit message itself and sends it to the chain's public REST address. Nothing here is stored or sent anywhere
 * but the chain: the key lives in this tab's memory for the length of one call. The API still reads the transaction
 * back from the chain before recording a gift, so a wrong hash or a failed transaction is refused as before.
 *
 * Keys are plain Cosmos secp256k1 (m/44'/118'/0'/0/0), the kind `chainctl` and the Go services use. The transaction
 * bytes are the same as lib/chain builds (lib/chain/testdata/deposit_tx_vector.json). An Ethereum-derived (m/44'/60')
 * address is a different key type and is not supported here.
 *
 * This module pulls in the signing libraries, so the page loads it only when someone asks to pay from a key.
 */
import { DirectSecp256k1HdWallet, DirectSecp256k1Wallet, type DirectSecp256k1HdWalletOptions } from "@cosmjs/proto-signing";
import { PubKey } from "cosmjs-types/cosmos/crypto/secp256k1/keys";
import { SignMode } from "cosmjs-types/cosmos/tx/signing/v1beta1/signing";
import { AuthInfo, SignDoc, TxBody, TxRaw } from "cosmjs-types/cosmos/tx/v1beta1/tx";
import { MsgExecuteContract } from "cosmjs-types/cosmwasm/wasm/v1/tx";

/** What GET /v1/donations/chain tells a browser about the chain. */
export type ChainInfo = {
  contract: string;
  denom: string;
  chain_id: string;
  rest_url: string;
  bech32_prefix: string;
  fee_amount: string;
  gas_limit: string;
};

export type DepositTx = { body: Uint8Array; authInfo: Uint8Array; signDoc: Uint8Array };

export type DepositParams = {
  sender: string;
  contract: string;
  msg: string; // the JSON of the Deposit message, exactly as it should reach the contract
  denom: string;
  amount: string;
  feeAmount: string;
  gasLimit: bigint;
  pubkey: Uint8Array; // 33-byte compressed secp256k1
  sequence: bigint;
  accountNumber: bigint;
  chainId: string;
};

const enc = new TextEncoder();

/** The three byte strings of a deposit transaction. A pure function: the tests hold it to the Go bytes. */
export function buildDepositTx(p: DepositParams): DepositTx {
  const msg = MsgExecuteContract.fromPartial({ sender: p.sender, contract: p.contract, msg: enc.encode(p.msg), funds: [{ denom: p.denom, amount: p.amount }] });
  const body = TxBody.encode(
    TxBody.fromPartial({ messages: [{ typeUrl: "/cosmwasm.wasm.v1.MsgExecuteContract", value: MsgExecuteContract.encode(msg).finish() }] }),
  ).finish();
  const authInfo = AuthInfo.encode(
    AuthInfo.fromPartial({
      signerInfos: [
        {
          publicKey: { typeUrl: "/cosmos.crypto.secp256k1.PubKey", value: PubKey.encode({ key: p.pubkey }).finish() },
          modeInfo: { single: { mode: SignMode.SIGN_MODE_DIRECT } },
          sequence: p.sequence,
        },
      ],
      fee: { amount: [{ denom: p.denom, amount: p.feeAmount }], gasLimit: p.gasLimit },
    }),
  ).finish();
  const signDoc = SignDoc.encode(SignDoc.fromPartial({ bodyBytes: body, authInfoBytes: authInfo, chainId: p.chainId, accountNumber: p.accountNumber })).finish();
  return { body, authInfo, signDoc };
}

export type OpenWallet = { address: string; balance: bigint; sign: (info: ChainInfo, signDocBytes: Uint8Array) => Promise<Uint8Array>; pubkey: Uint8Array };

const HEX64 = /^(0x)?[0-9a-fA-F]{64}$/;
const hexToBytes = (h: string) => Uint8Array.from(h.replace(/^0x/, "").match(/../g) ?? [], (b) => parseInt(b, 16));
const b64 = (b: Uint8Array) => btoa(String.fromCharCode(...b));
const unb64 = (s: string) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0));

/** A wallet from a 12 to 24 word recovery phrase, or a 64-hex-character private key. */
async function walletFrom(secret: string, prefix: string) {
  const s = secret.trim();
  if (HEX64.test(s)) return DirectSecp256k1Wallet.fromKey(hexToBytes(s), prefix);
  const words = s.split(/\s+/);
  if (![12, 15, 18, 21, 24].includes(words.length)) {
    throw new Error("Paste a 12 or 24 word recovery phrase, or a private key of 64 hex characters.");
  }
  const opts: Partial<DirectSecp256k1HdWalletOptions> = { prefix };
  try {
    return await DirectSecp256k1HdWallet.fromMnemonic(words.join(" "), opts);
  } catch {
    throw new Error("That recovery phrase is not valid. Check the words and their order.");
  }
}

async function rest<T>(info: ChainInfo, path: string, init?: RequestInit): Promise<{ status: number; data: T }> {
  const res = await fetch(info.rest_url.replace(/\/$/, "") + path, init);
  const data = (await res.json().catch(() => ({}))) as T;
  return { status: res.status, data };
}

/** The first object in a node's account answer that carries both numbers (accounts nest a base account in several ways). */
function accountNumbers(v: unknown): { accountNumber: bigint; sequence: bigint } | null {
  if (!v || typeof v !== "object") return null;
  const o = v as Record<string, unknown>;
  if (typeof o.account_number === "string" && typeof o.sequence === "string") {
    return { accountNumber: BigInt(o.account_number), sequence: BigInt(o.sequence) };
  }
  for (const k of Object.keys(o)) {
    const n = accountNumbers(o[k]);
    if (n) return n;
  }
  return null;
}

async function balanceOf(info: ChainInfo, address: string): Promise<bigint> {
  const { status, data } = await rest<{ balance?: { amount?: string } }>(info, `/cosmos/bank/v1beta1/balances/${encodeURIComponent(address)}/by_denom?denom=${encodeURIComponent(info.denom)}`);
  if (status !== 200) throw new Error("The chain did not answer the balance question. Try again in a moment.");
  return BigInt(data.balance?.amount ?? "0");
}

/** Opens a wallet from what the person pasted and reads its balance. The key is only held by the returned closure. */
export async function openWallet(secret: string, info: ChainInfo): Promise<OpenWallet> {
  const wallet = await walletFrom(secret, info.bech32_prefix);
  const [account] = await wallet.getAccounts();
  const address = account.address;
  const balance = await balanceOf(info, address);
  return {
    address,
    balance,
    pubkey: account.pubkey,
    sign: async (_info, signDocBytes) => {
      const doc = SignDoc.decode(signDocBytes);
      const { signature } = await wallet.signDirect(address, doc);
      return unb64(signature.signature);
    },
  };
}

/** Signs and sends one deposit, waits for the chain to include it, and returns the transaction hash. */
export async function sendDeposit(w: OpenWallet, info: ChainInfo, args: { amount: string; msg: string }, pollMs = 1500): Promise<string> {
  const need = BigInt(args.amount) + BigInt(info.fee_amount);
  if (w.balance < need) {
    throw new Error(`This wallet holds ${w.balance} ${info.denom} but needs ${need} (the gift plus a ${info.fee_amount} fee). Fund it, or use another wallet.`);
  }
  const acct = await rest<{ account?: unknown; message?: string }>(info, `/cosmos/auth/v1beta1/accounts/${encodeURIComponent(w.address)}`);
  const nums = acct.status === 200 ? accountNumbers(acct.data.account) : null;
  if (!nums) throw new Error("The chain has no account for this wallet yet: it has to receive coins first.");

  const tx = buildDepositTx({
    sender: w.address, contract: info.contract, msg: args.msg, denom: info.denom, amount: args.amount,
    feeAmount: info.fee_amount, gasLimit: BigInt(info.gas_limit), pubkey: w.pubkey, sequence: nums.sequence, accountNumber: nums.accountNumber, chainId: info.chain_id,
  });
  const sig = await w.sign(info, tx.signDoc);
  const raw = TxRaw.encode(TxRaw.fromPartial({ bodyBytes: tx.body, authInfoBytes: tx.authInfo, signatures: [sig] })).finish();

  const sent = await rest<{ tx_response?: { code?: number; txhash?: string; raw_log?: string } }>(info, "/cosmos/tx/v1beta1/txs", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ tx_bytes: b64(raw), mode: "BROADCAST_MODE_SYNC" }),
  });
  const r = sent.data.tx_response;
  if (!r?.txhash) throw new Error("The chain refused the transaction. Try again in a moment.");
  if (r.code) throw new Error(`The chain refused the transaction: ${(r.raw_log ?? "").slice(0, 200) || `code ${r.code}`}`);

  // Included, and succeeded? A failed one costs only the fee and moves no gift.
  for (let i = 0; i < 30; i++) {
    await new Promise((ok) => setTimeout(ok, pollMs));
    const got = await rest<{ tx_response?: { code?: number; raw_log?: string } }>(info, `/cosmos/tx/v1beta1/txs/${r.txhash}`);
    if (got.status === 200 && got.data.tx_response) {
      if (got.data.tx_response.code) throw new Error(`The chain included the transaction but it failed: ${(got.data.tx_response.raw_log ?? "").slice(0, 200)}`);
      return r.txhash.toUpperCase();
    }
  }
  throw new Error(`The transaction was sent (${r.txhash}) but is not on the chain yet. Use the Record my gift button below in a minute to record it.`);
}
