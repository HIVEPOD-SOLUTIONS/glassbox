package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"

	"glassbox/lib/chain"
)

// What the treasury holds. Usually the native coin (umec). A treasury can instead hold an MRC20 (CW20) token, a stablecoin: its contract
// address is in the treasury's config (`cw20`) and `denom` is then the token's symbol. The two differ in three ways this file keeps in one place:
// a balance is read from the token contract, a transfer is a call to the token contract, and the network fee is still paid in the native coin,
// so a wallet that holds only the token cannot send anything.

func (c *treasuryConfig) isToken() bool { return c.Cw20 != "" }

// bankBalance reads an address's balance of a native denom. Balances are public, so no key is opened to look.
func (v *chainVerifier) bankBalance(ctx context.Context, addr, denom string) (*big.Int, error) {
	code, body, err := v.get(ctx, "/cosmos/bank/v1beta1/balances/"+url.PathEscape(addr)+"/by_denom?denom="+url.QueryEscape(denom))
	if err != nil || code != http.StatusOK {
		return nil, errors.New("the chain did not answer")
	}
	var r struct {
		Balance struct {
			Amount string `json:"amount"`
		} `json:"balance"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, errors.New("the balance could not be read")
	}
	n, ok := new(big.Int).SetString(r.Balance.Amount, 10)
	if !ok || n.Sign() < 0 {
		return nil, errors.New("the balance could not be read")
	}
	return n, nil
}

// tokenBalance asks a token contract what an address holds.
func (v *chainVerifier) tokenBalance(ctx context.Context, token, addr string) (*big.Int, error) {
	q, _ := json.Marshal(map[string]any{"balance": map[string]string{"address": addr}})
	code, body, err := v.get(ctx, "/cosmwasm/wasm/v1/contract/"+url.PathEscape(token)+"/smart/"+base64.URLEncoding.EncodeToString(q))
	if err != nil || code != http.StatusOK {
		return nil, errors.New("the chain did not answer")
	}
	var r struct {
		Data struct {
			Balance string `json:"balance"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil || !uintDigitsRe.MatchString(r.Data.Balance) {
		return nil, errors.New("the balance could not be read")
	}
	n, _ := new(big.Int).SetString(r.Data.Balance, 10)
	return n, nil
}

// assetBalance is an address's holding of what the treasury holds: its native coin or its token.
func (v *chainVerifier) assetBalance(ctx context.Context, cfg *treasuryConfig, addr string) (*big.Int, error) {
	if cfg.isToken() {
		return v.tokenBalance(ctx, cfg.Cw20, addr)
	}
	return v.bankBalance(ctx, addr, cfg.Denom)
}

// separateFee says whether the treasury's asset is not the coin that pays network fees: a token never is, and a native coin is not when
// ME_FEE_DENOM names another (a bank-denom stablecoin). A wallet then needs both coins.
func (g *giftWallets) separateFee(cfg *treasuryConfig) bool {
	return cfg.isToken() || (g.feeDenom != "" && g.feeDenom != cfg.Denom)
}

// feeCoin is the coin a wallet pays the network fee in. With a native treasury that is the treasury's own coin, unless ME_FEE_DENOM names another.
// With a token it is ME_FEE_DENOM, which must then be set: the token cannot pay a fee.
func (g *giftWallets) feeCoin(cfg *treasuryConfig) (string, error) {
	if !g.separateFee(cfg) {
		return cfg.Denom, nil
	}
	if g.feeDenom == "" {
		return "", errors.New("this treasury holds a stablecoin, so ME_FEE_DENOM (the native coin that pays network fees) must be set")
	}
	return g.feeDenom, nil
}

// walletFunds is what an address holds against what one payment from it needs.
type walletFunds struct {
	Separate           bool     // the asset and the fee coin are different coins
	Granted            bool     // a fee grant from the charity can pay the fee, so the wallet need not hold the fee coin
	Asset, Fee         *big.Int // holdings of the treasury's asset, and of the fee coin (the same figure with a native treasury)
	AssetNeed, FeeNeed *big.Int // with a native treasury the asset need includes the fee and the fee need is zero
	FeeDenom           string
	FeeUnits           *big.Int // one payment's network fee
}

// fundsFor reads addr's holdings and what sending `amount` of the treasury's asset from it needs, the network fee included.
func (a *App) fundsFor(ctx context.Context, cfg *treasuryConfig, addr string, amount *big.Int) (*walletFunds, error) {
	fee, _ := new(big.Int).SetString(a.donors.chain.feeAmount, 10)
	feeCoin, err := a.donors.chain.feeCoin(cfg)
	if err != nil {
		return nil, err
	}
	bal, err := a.chainVerify.assetBalance(ctx, cfg, addr)
	if err != nil {
		return nil, err
	}
	if !a.donors.chain.separateFee(cfg) {
		return &walletFunds{Asset: bal, Fee: bal, AssetNeed: new(big.Int).Add(amount, fee), FeeNeed: new(big.Int), FeeDenom: feeCoin, FeeUnits: fee}, nil
	}
	feeBal, err := a.chainVerify.bankBalance(ctx, addr, feeCoin)
	if err != nil {
		return nil, err
	}
	return &walletFunds{Separate: true, Granted: a.feeGrantCovers(ctx, cfg, addr, fee), Asset: bal, Fee: feeBal, AssetNeed: new(big.Int).Set(amount), FeeNeed: fee, FeeDenom: feeCoin, FeeUnits: fee}, nil
}

func (f *walletFunds) enough() bool {
	return f.Asset.Cmp(f.AssetNeed) >= 0 && (f.Granted || f.Fee.Cmp(f.FeeNeed) >= 0)
}

// shortfall is the asset the wallet is short by, and the fee coin it is short by (zero when it is not short).
func (f *walletFunds) shortfall() (asset, fee *big.Int) {
	asset, fee = new(big.Int), new(big.Int)
	if d := new(big.Int).Sub(f.AssetNeed, f.Asset); d.Sign() > 0 {
		asset = d
	}
	if d := new(big.Int).Sub(f.FeeNeed, f.Fee); d.Sign() > 0 && !f.Granted {
		fee = d
	}
	return
}

// explain is the sentence for a donor whose wallet is short.
func (f *walletFunds) explain(cfg *treasuryConfig, what string) string {
	if !f.Separate {
		return fmt.Sprintf("your wallet holds %s %s and %s needs %s (the amount and a %s network fee)", f.Asset, cfg.Denom, what, f.AssetNeed, f.FeeUnits)
	}
	s, fee := f.shortfall()
	switch {
	case s.Sign() > 0 && fee.Sign() > 0:
		return fmt.Sprintf("your wallet holds %s %s and %s needs %s, and it holds %s %s but a network fee is %s %s", f.Asset, cfg.Denom, what, f.AssetNeed, f.Fee, f.FeeDenom, f.FeeNeed, f.FeeDenom)
	case s.Sign() > 0:
		return fmt.Sprintf("your wallet holds %s %s and %s needs %s", f.Asset, cfg.Denom, what, f.AssetNeed)
	}
	return fmt.Sprintf("your wallet needs %s %s for the network fee and holds %s: get a little %s from the faucet", f.FeeNeed, f.FeeDenom, f.Fee, f.FeeDenom)
}

// coverFee asks the sponsor, if there is one, to cover addr's network fee before a payment from it, and reports whether a fee grant now pays it.
func (a *App) coverFee(ctx context.Context, cfg *treasuryConfig, donorID, addr string) {
	a.sponsorFee(ctx, cfg, donorID, addr)
}

// sendAsset moves units of the treasury's asset from cl's account to `to`: a bank send, or a call to the token contract. `to` is always an
// address this module chose.
func sendAsset(ctx context.Context, cl *chain.Client, cfg *treasuryConfig, to string, units *big.Int) (string, sendOutcome, error) {
	if !cfg.isToken() {
		return sendCoins(ctx, cl, to, cfg.Denom, units)
	}
	msg, err := chain.Cw20TransferMsg(to, units.String())
	if err != nil {
		return "", sentRetry, err
	}
	res, err := cl.ExecuteTx(ctx, cfg.Cw20, msg, nil)
	return classifySend(res, err)
}

// depositIntoTreasury makes a deposit from cl's account: the treasury's Deposit with the coin as funds, or the token's Send with the
// treasury's Deposit as the hook. Either way the treasury emits the same glassbox_deposit event.
func depositIntoTreasury(ctx context.Context, cl *chain.Client, treasury string, cfg *treasuryConfig, ref, program string, units *big.Int) (*chain.TxResult, error) {
	if !cfg.isToken() {
		msg, err := chain.TreasuryDepositMsg(ref, program)
		if err != nil {
			return nil, err
		}
		return cl.ExecuteTx(ctx, treasury, msg, []chain.Coin{{Denom: cfg.Denom, Amount: units.String()}})
	}
	msg, err := chain.TreasuryTokenDepositMsg(treasury, units.String(), ref, program)
	if err != nil {
		return nil, err
	}
	return cl.ExecuteTx(ctx, cfg.Cw20, msg, nil)
}

// feeBalanceOf is addr's balance of the fee coin.
func (a *App) feeBalanceOf(ctx context.Context, cfg *treasuryConfig, addr string) (*big.Int, string, error) {
	feeCoin, err := a.donors.chain.feeCoin(cfg)
	if err != nil {
		return nil, "", err
	}
	bal, err := a.chainVerify.bankBalance(ctx, addr, feeCoin)
	return bal, feeCoin, err
}

// tokenTransferSeen reports whether one transaction's events hold a token transfer of exactly units from `from` to `to` on token.
func tokenTransferIn(events []chain.Event, token, from, to string, units *big.Int) bool {
	for _, ev := range events {
		if ev.Type != "wasm" {
			continue
		}
		at := map[string]string{}
		for _, x := range ev.Attributes {
			if _, seen := at[x.Key]; !seen {
				at[x.Key] = x.Value
			}
		}
		if at["_contract_address"] == token && at["action"] == "transfer" && at["from"] == from && at["to"] == to && at["amount"] == units.String() {
			return true
		}
	}
	return false
}
